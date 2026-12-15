// Build a static card-lookup site from MTGJSON AtomicCards.
//
// Output goes to ./site
//
//	cards/<slug>.txt    plain-text card page (one per card, one per face name)
//	cards/<slug>.html   same text wrapped in minimal HTML
//	game-changers.txt   current Commander Game Changers
//	names.txt           "<name><TAB><slug>" for every page
//	cards.json.gz       slimmed data for scripts
//	meta.json           build date and MTGJSON version
//	index.html          landing page
//
// Environment
//
//	FULL=1        build every card (default: only prototypeCards)
//	ATOMIC_PATH   read a local AtomicCards.json(.gz) instead of downloading
//
// Standard library only, so no go.mod is needed: go run main.go
package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	sourceURL = "https://mtgjson.com/api/v5/AtomicCards.json.gz"
	userAgent = "commander-card-site/0.1 (GitHub Actions static build)"
	outDir    = "site"
	wubrg     = "WUBRG"
)

// Chosen to exercise awkward names: apostrophes, commas, accents,
// split / adventure / transform / modal cards, a banned card, Game Changers.
var prototypeCards = []string{
	"Sol Ring",
	"Rhystic Study",
	"Cyclonic Rift",
	"Gaea's Cradle",
	"Y'shtola, Night's Blessed",
	"Helga, Skittish Seer",
	"Lim-Dûl's Vault",
	"Golos, Tireless Pilgrim",
	"Fire // Ice",
	"Bonecrusher Giant // Stomp",
	"Delver of Secrets // Insectile Aberration",
	"Malakir Rebirth // Malakir Mire",
}

// flex accepts a JSON string or number and keeps it as text.
type flex string

func (f *flex) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*f = flex(s)
		return nil
	}
	if string(b) != "null" {
		*f = flex(string(b))
	}
	return nil
}

type ruling struct {
	Date string `json:"date"`
	Text string `json:"text"`
}

type face struct {
	Name          string            `json:"name"`
	FaceName      string            `json:"faceName"`
	Side          string            `json:"side"`
	Layout        string            `json:"layout"`
	ManaCost      string            `json:"manaCost"`
	ManaValue     *float64          `json:"manaValue"`
	FaceManaValue *float64          `json:"faceManaValue"`
	Type          string            `json:"type"`
	Text          string            `json:"text"`
	Power         *flex             `json:"power"`
	Toughness     *flex             `json:"toughness"`
	Loyalty       flex              `json:"loyalty"`
	Defense       flex              `json:"defense"`
	Keywords      []string          `json:"keywords"`
	ColorIdentity []string          `json:"colorIdentity"`
	Legalities    map[string]string `json:"legalities"`
	Leadership    *struct {
		Commander bool `json:"commander"`
	} `json:"leadershipSkills"`
	IsGameChanger bool     `json:"isGameChanger"`
	Rulings       []ruling `json:"rulings"`
}

type atomic struct {
	Meta struct {
		Date    string `json:"date"`
		Version string `json:"version"`
	} `json:"meta"`
	Data map[string][]face `json:"data"`
}

type slimFace struct {
	Name           string   `json:"name,omitempty"`
	ManaCost       string   `json:"manaCost,omitempty"`
	ManaValue      string   `json:"manaValue,omitempty"`
	Type           string   `json:"type,omitempty"`
	Text           string   `json:"text,omitempty"`
	Keywords       []string `json:"keywords,omitempty"`
	Loyalty        string   `json:"loyalty,omitempty"`
	Defense        string   `json:"defense,omitempty"`
	PowerToughness string   `json:"powerToughness,omitempty"`
}

type summary struct {
	Layout            string   `json:"layout"`
	ColorIdentity     []string `json:"colorIdentity"`
	CommanderLegality string   `json:"commanderLegality"`
	GameChanger       bool     `json:"gameChanger"`
	CanBeCommander    bool     `json:"canBeCommander"`
}

type slimCard struct {
	Name string `json:"name"`
	Slug string `json:"slug"`
	summary
	Faces []slimFace `json:"faces"`
}

type buildInfo struct {
	BuiltAt        string   `json:"built_at"`
	Mode           string   `json:"mode"`
	Cards          int      `json:"cards"`
	Pages          int      `json:"pages"`
	GameChangers   int      `json:"game_changers"`
	MTGJSONVersion string   `json:"mtgjson_version"`
	MTGJSONDate    string   `json:"mtgjson_date"`
	Source         string   `json:"source"`
	Missing        []string `json:"missing"`
}

func loadAtomic() (*atomic, error) {
	var src io.ReadCloser
	if path := os.Getenv("ATOMIC_PATH"); path != "" {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		src = f
	} else {
		req, err := http.NewRequest("GET", sourceURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", userAgent)
		resp, err := (&http.Client{Timeout: 10 * time.Minute}).Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, fmt.Errorf("download %s: %s", sourceURL, resp.Status)
		}
		src = resp.Body
	}
	defer src.Close()

	var r io.Reader = bufio.NewReaderSize(src, 1<<20)
	if magic, err := r.(*bufio.Reader).Peek(2); err == nil && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		r = gz
	}
	var a atomic
	if err := json.NewDecoder(r).Decode(&a); err != nil {
		return nil, fmt.Errorf("parse AtomicCards: %w", err)
	}
	return &a, nil
}

var (
	nonAlnum = regexp.MustCompile(`[^a-z0-9]+`)
	// Accent folding without external packages. Anything not listed here
	// simply becomes a hyphen; names.txt is the authoritative name-to-slug map.
	fold = strings.NewReplacer(
		"à", "a", "á", "a", "â", "a", "ã", "a", "ä", "a", "å", "a", "ā", "a",
		"è", "e", "é", "e", "ê", "e", "ë", "e", "ē", "e",
		"ì", "i", "í", "i", "î", "i", "ï", "i", "ī", "i",
		"ò", "o", "ó", "o", "ô", "o", "õ", "o", "ö", "o", "ø", "o", "ō", "o",
		"ù", "u", "ú", "u", "û", "u", "ü", "u", "ū", "u",
		"ý", "y", "ÿ", "y", "ñ", "n", "ç", "c", "č", "c", "š", "s", "ž", "z",
		"ł", "l", "ð", "d", "þ", "th", "ß", "ss", "æ", "ae", "œ", "oe",
		"'", "", "\u2019", "",
	)
)

func slugify(name string) string {
	s := fold.Replace(strings.ToLower(name))
	s = strings.Trim(nonAlnum.ReplaceAllString(s, "-"), "-")
	if s == "" {
		return "unnamed"
	}
	return s
}

func fmtMV(v *float64) string {
	if v == nil {
		return ""
	}
	if *v == float64(int64(*v)) {
		return strconv.FormatInt(int64(*v), 10)
	}
	return strconv.FormatFloat(*v, 'f', -1, 64)
}

func summarize(faces []face) summary {
	seen := map[string]bool{}
	ci := []string{}
	for _, f := range faces {
		for _, c := range f.ColorIdentity {
			if !seen[c] {
				seen[c] = true
				ci = append(ci, c)
			}
		}
	}
	sort.Slice(ci, func(i, j int) bool {
		return strings.Index(wubrg, ci[i]) < strings.Index(wubrg, ci[j])
	})
	s := summary{Layout: faces[0].Layout, ColorIdentity: ci, CommanderLegality: "Not legal"}
	if s.Layout == "" {
		s.Layout = "normal"
	}
	if v := faces[0].Legalities["commander"]; v != "" {
		s.CommanderLegality = v
	}
	for _, f := range faces {
		s.GameChanger = s.GameChanger || f.IsGameChanger
		s.CanBeCommander = s.CanBeCommander || (f.Leadership != nil && f.Leadership.Commander)
	}
	return s
}

func slim(f face) slimFace {
	out := slimFace{
		Name:     f.FaceName,
		ManaCost: f.ManaCost,
		Type:     f.Type,
		Text:     f.Text,
		Keywords: f.Keywords,
		Loyalty:  string(f.Loyalty),
		Defense:  string(f.Defense),
	}
	if out.Name == "" {
		out.Name = f.Name
	}
	if f.FaceManaValue != nil {
		out.ManaValue = fmtMV(f.FaceManaValue)
	} else {
		out.ManaValue = fmtMV(f.ManaValue)
	}
	if f.Power != nil {
		t := ""
		if f.Toughness != nil {
			t = string(*f.Toughness)
		}
		out.PowerToughness = string(*f.Power) + "/" + t
	}
	return out
}

func orDefault(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

func yesNo(b bool) string {
	if b {
		return "Yes"
	}
	return "No"
}

func renderCard(name string, faces []face, footer string) string {
	s := summarize(faces)
	lines := []string{
		"Name: " + name,
		"Layout: " + s.Layout,
		"Color identity: " + orDefault(strings.Join(s.ColorIdentity, ", "), "Colorless"),
		"Commander legality: " + s.CommanderLegality,
		"Game Changer: " + yesNo(s.GameChanger),
		"Can be your commander: " + yesNo(s.CanBeCommander),
	}
	for _, f := range faces {
		ff := slim(f)
		lines = append(lines, "")
		if len(faces) > 1 {
			label := "Card"
			if f.Side != "" {
				label = "Face"
			}
			lines = append(lines, fmt.Sprintf("--- %s: %s ---", label, orDefault(ff.Name, name)))
		}
		lines = append(lines, "Mana cost: "+orDefault(ff.ManaCost, "none"))
		if ff.ManaValue != "" {
			lines = append(lines, "Mana value: "+ff.ManaValue)
		}
		lines = append(lines, "Type: "+orDefault(ff.Type, "unknown"))
		if ff.PowerToughness != "" {
			lines = append(lines, "Power/Toughness: "+ff.PowerToughness)
		}
		if ff.Loyalty != "" {
			lines = append(lines, "Loyalty: "+ff.Loyalty)
		}
		if ff.Defense != "" {
			lines = append(lines, "Defense: "+ff.Defense)
		}
		if len(ff.Keywords) > 0 {
			lines = append(lines, "Keywords: "+strings.Join(ff.Keywords, ", "))
		}
		lines = append(lines, "Oracle text:", orDefault(ff.Text, "(no rules text)"))
	}

	seen := map[ruling]bool{}
	var rulings []ruling
	for _, f := range faces {
		for _, r := range f.Rulings {
			if !seen[r] {
				seen[r] = true
				rulings = append(rulings, r)
			}
		}
	}
	sort.Slice(rulings, func(i, j int) bool {
		if rulings[i].Date != rulings[j].Date {
			return rulings[i].Date < rulings[j].Date
		}
		return rulings[i].Text < rulings[j].Text
	})
	if len(rulings) > 0 {
		lines = append(lines, "", "Rulings:")
		for _, r := range rulings {
			lines = append(lines, "- "+r.Date+": "+r.Text)
		}
	}
	lines = append(lines, "", footer)
	return strings.Join(lines, "\n") + "\n"
}

func sortedKeys(m map[string][]face) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func selectCards(data map[string][]face, full bool) (map[string][]face, []string) {
	missing := []string{}
	if full {
		return data, missing
	}
	byKey, byFace := map[string]string{}, map[string]string{}
	for _, key := range sortedKeys(data) {
		byKey[strings.ToLower(key)] = key
		for _, f := range data[key] {
			if f.FaceName != "" {
				if _, ok := byFace[strings.ToLower(f.FaceName)]; !ok {
					byFace[strings.ToLower(f.FaceName)] = key
				}
			}
		}
	}
	chosen := map[string][]face{}
	for _, want := range prototypeCards {
		key, ok := byKey[strings.ToLower(want)]
		if !ok {
			key, ok = byFace[strings.ToLower(want)]
		}
		if ok {
			chosen[key] = data[key]
		} else {
			missing = append(missing, want)
		}
	}
	return chosen, missing
}

func write(path, content string) {
	if err := os.WriteFile(filepath.Join(outDir, path), []byte(content), 0o644); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "ERROR:", err)
	os.Exit(1)
}

type pageEntry struct {
	prio int
	name string
	text string
}

func main() {
	full := os.Getenv("FULL") == "1"
	raw, err := loadAtomic()
	if err != nil {
		fail(err)
	}
	footer := fmt.Sprintf(
		"Data: MTGJSON %s (%s). Unofficial fan content; card text belongs to Wizards of the Coast.",
		orDefault(raw.Meta.Version, "?"), orDefault(raw.Meta.Date, "?"))

	selected, missing := selectCards(raw.Data, full)
	if len(selected) == 0 {
		fail(fmt.Errorf("no cards selected; nothing to build"))
	}
	for _, name := range missing {
		fmt.Println("WARNING: prototype card not found in MTGJSON:", name)
	}

	// slug -> card name -> page; face names alias the whole card.
	pages := map[string]map[string]pageEntry{}
	nameSet := map[[2]string]bool{}
	var slimCards []slimCard
	for _, name := range sortedKeys(selected) {
		faces := append([]face(nil), selected[name]...)
		if len(faces) == 0 {
			continue
		}
		sort.SliceStable(faces, func(i, j int) bool { return faces[i].Side < faces[j].Side })
		text := renderCard(name, faces, footer)
		slug := slugify(name)
		if pages[slug] == nil {
			pages[slug] = map[string]pageEntry{}
		}
		pages[slug][name] = pageEntry{0, name, text}
		nameSet[[2]string{name, slug}] = true

		sc := slimCard{Name: name, Slug: slug, summary: summarize(faces)}
		for _, f := range faces {
			sc.Faces = append(sc.Faces, slim(f))
			if f.FaceName == "" || slugify(f.FaceName) == slug {
				continue
			}
			alias := slugify(f.FaceName)
			if pages[alias] == nil {
				pages[alias] = map[string]pageEntry{}
			}
			if _, ok := pages[alias][name]; !ok {
				pages[alias][name] = pageEntry{1, name, text}
			}
			nameSet[[2]string{f.FaceName, alias}] = true
		}
		slimCards = append(slimCards, sc)
	}

	if err := os.MkdirAll(filepath.Join(outDir, "cards"), 0o755); err != nil {
		fail(err)
	}
	for slug, entries := range pages {
		ordered := make([]pageEntry, 0, len(entries))
		for _, e := range entries {
			ordered = append(ordered, e)
		}
		sort.Slice(ordered, func(i, j int) bool {
			if ordered[i].prio != ordered[j].prio {
				return ordered[i].prio < ordered[j].prio
			}
			return ordered[i].name < ordered[j].name
		})
		texts := make([]string, len(ordered))
		for i, e := range ordered {
			texts[i] = e.text
		}
		body := strings.Join(texts, "\n==========\n\n")
		write("cards/"+slug+".txt", body)
		write("cards/"+slug+".html",
			"<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\"><title>"+
				html.EscapeString(ordered[0].name)+"</title></head>\n<body><pre>"+
				html.EscapeString(body)+"</pre></body></html>\n")
	}

	names := make([][2]string, 0, len(nameSet))
	for n := range nameSet {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := strings.ToLower(names[i][0]), strings.ToLower(names[j][0])
		if a != b {
			return a < b
		}
		return names[i][1] < names[j][1]
	})
	var nb strings.Builder
	for _, n := range names {
		nb.WriteString(n[0] + "\t" + n[1] + "\n")
	}
	write("names.txt", nb.String())

	// The Game Changer list always comes from the full data set.
	var changers []string
	for _, key := range sortedKeys(raw.Data) {
		for _, f := range raw.Data[key] {
			if f.IsGameChanger {
				changers = append(changers, key)
				break
			}
		}
	}
	write("game-changers.txt", fmt.Sprintf("Commander Game Changers (%d cards)\n%s\n\n%s\n",
		len(changers), footer, strings.Join(changers, "\n")))

	var jb bytes.Buffer
	enc := json.NewEncoder(&jb)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(slimCards); err != nil {
		fail(err)
	}
	var zb bytes.Buffer
	gz := gzip.NewWriter(&zb)
	gz.Write(jb.Bytes())
	gz.Close()
	write("cards.json.gz", zb.String())

	info := buildInfo{
		BuiltAt:        time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		Mode:           map[bool]string{true: "full", false: "prototype"}[full],
		Cards:          len(selected),
		Pages:          len(pages),
		GameChangers:   len(changers),
		MTGJSONVersion: raw.Meta.Version,
		MTGJSONDate:    raw.Meta.Date,
		Source:         sourceURL,
		Missing:        missing,
	}
	infoJSON, _ := json.MarshalIndent(info, "", "  ")
	write("meta.json", string(infoJSON)+"\n")

	links := ""
	if !full {
		var lb strings.Builder
		lb.WriteString("<h2>Prototype cards</h2>\n<ul>\n")
		for _, n := range names {
			fmt.Fprintf(&lb, "<li>%s: <a href=\"cards/%s.txt\">cards/%s.txt</a> | "+
				"<a href=\"cards/%s.html\">cards/%s.html</a></li>\n",
				html.EscapeString(n[0]), n[1], n[1], n[1], n[1])
		}
		lb.WriteString("</ul>\n")
		links = lb.String()
	}
	write("index.html", "<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\">"+
		"<title>Commander card lookup</title></head>\n<body>\n<h1>Commander card lookup</h1>\n"+
		fmt.Sprintf("<p>Static card data for deck reviews. Mode: %s. Cards: %d. Built %s from MTGJSON %s.</p>\n",
			info.Mode, info.Cards, info.BuiltAt, html.EscapeString(info.MTGJSONVersion))+
		"<p>One page per card at <code>cards/&lt;slug&gt;.txt</code> (or <code>.html</code>). "+
		"Slug rule: lowercase the name, drop accents and apostrophes, turn every other run of "+
		"non-alphanumeric characters into one hyphen. Example: <code>Y'shtola, Night's Blessed</code> "+
		"becomes <code>yshtola-nights-blessed</code>. Each face of a multi-face card also has its own page. "+
		"names.txt is the authoritative name-to-slug map.</p>\n"+
		"<ul>\n<li><a href=\"game-changers.txt\">game-changers.txt</a></li>\n"+
		"<li><a href=\"names.txt\">names.txt</a> (name to slug)</li>\n"+
		"<li><a href=\"meta.json\">meta.json</a></li>\n"+
		"<li><a href=\"cards.json.gz\">cards.json.gz</a></li>\n</ul>\n"+
		links+"<p>"+html.EscapeString(footer)+"</p>\n</body></html>\n")

	fmt.Println(string(infoJSON))
}
