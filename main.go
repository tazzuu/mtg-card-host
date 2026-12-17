// Build a static card-lookup site from MTGJSON AtomicCards.
//
// Output goes to ./site
//
//	cards/<slug>.txt           plain-text card page, exactly one card per page
//	cards/<slug>.rulings.txt   that card's rulings (only when it has any)
//	game-changers.txt          current Commander Game Changers
//	names.txt                  "<name><TAB><slug>" for every page
//	cards.json.gz              slimmed data for scripts
//	meta.json                  build date, MTGJSON version, build counts
//	index.html                 landing page with the usage notes
//	llms.txt                   the same usage notes as plain text
//	<anything in ./static>     copied to the site root as-is (guide.txt lives there)
//
// Page rules
//
//   - A card's own name always owns its slug.
//   - Two different names with the same slug: the Commander-legal one keeps
//     the slug, the others get -2, -3 (listed in meta.json and names.txt).
//   - A face name gets a page only when no card owns that slug. If several
//     cards share the face name, the page just points to each of them.
//   - Reversible printings ("X // X") are skipped when every face already
//     has its own card entry.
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
	staticDir = "static"
	wubrg     = "WUBRG"
)

// usageNotes is the "how to use this site" text. It is written as plain
// documentation and appears on the landing page and in llms.txt.
var usageNotes = []string{
	"Each card has exactly one page at cards/<slug>.txt. Build the slug from the card name: " +
		"lowercase it, drop accents and apostrophes, and turn every other run of non-alphanumeric " +
		"characters into one hyphen. \"Y'shtola, Night's Blessed\" becomes yshtola-nights-blessed, " +
		"and \"Wear // Tear\" or \"Wear/Tear\" becomes wear-tear.",
	"If that page is missing, look the name up in names.txt (name, tab, slug). A face name has its " +
		"own page unless another card owns that slug. The few names that would share a slug are " +
		"listed under renamed_slugs in meta.json.",
	"A card page gives the name, layout, color identity, Commander legality, Game Changer status " +
		"and whether the card can be a commander, then the mana cost, mana value, type and Oracle " +
		"text of each face.",
	"Rulings are kept apart. When a card page has a \"Rulings:\" line, they are at " +
		"cards/<slug>.rulings.txt.",
	"game-changers.txt is the current Commander Game Changers list. It does not give each card's " +
		"category, and this site does not hold the bracket rules. Read the current Wizards of the " +
		"Coast Commander brackets article for those.",
	"meta.json gives the build time and the MTGJSON version. Say which data date you relied on. " +
		"A card that is missing here may be newer than the data.",
	"Card text is exact only when a page is read as raw text, for example in a browser, by a " +
		"script, or by a tool that returns the page unchanged. A tool that summarises pages can " +
		"reword rules text. Treat summarised text as unverified, and confirm the exact wording of " +
		"any card that a conclusion depends on.",
	"cards.json.gz holds the same data for scripts: one gzipped JSON array with one entry per " +
		"card, giving its name, slug, legality, Game Changer flag and faces.",
}

const guideNote = "guide.txt describes a method for reviewing or building a Commander deck with this data."

// exampleCards are linked from the landing page and llms.txt to show how
// names turn into page addresses. Any that are not in the build are left out.
var exampleCards = []struct{ name, note string }{
	{"Sol Ring", "a plain name"},
	{"Y'shtola, Night's Blessed", "apostrophes and a comma"},
	{"Lim-Dûl's Vault", "an accent, a hyphen and an apostrophe"},
	{"Fire // Ice", "a split card, both halves on one page"},
	{"Tergrid, God of Fright // Tergrid's Lantern", "a double-faced card, both faces on one page"},
	{"Tergrid's Lantern", "a back-face name, which opens the same double-faced card"},
}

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
	BuiltAt           string            `json:"built_at"`
	Mode              string            `json:"mode"`
	Cards             int               `json:"cards"`
	Pages             int               `json:"pages"`
	Names             int               `json:"names"`
	RulingsPages      int               `json:"rulings_pages"`
	GameChangers      int               `json:"game_changers"`
	SkippedReversible int               `json:"skipped_reversible"`
	RenamedSlugs      map[string]string `json:"renamed_slugs"`
	SharedFacePages   []string          `json:"shared_face_pages"`
	StaticFiles       []string          `json:"static_files"`
	MTGJSONVersion    string            `json:"mtgjson_version"`
	MTGJSONDate       string            `json:"mtgjson_date"`
	Source            string            `json:"source"`
	Missing           []string          `json:"missing"`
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
		"'", "", "’", "",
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

// renderCard writes the card page. Rulings live in their own file, so the
// page only says how many there are and where to find them.
func renderCard(name string, faces []face, rulingsNote, footer string) string {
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
		lines = append(lines, "Oracle text:", orDefault(ff.Text, "(no rules text)"))
	}
	lines = append(lines, "")
	if rulingsNote != "" {
		lines = append(lines, rulingsNote)
	}
	lines = append(lines, footer)
	return strings.Join(lines, "\n") + "\n"
}

// collectRulings keeps one copy of each ruling text, with its newest date.
func collectRulings(faces []face) []ruling {
	newest := map[string]string{}
	for _, f := range faces {
		for _, r := range f.Rulings {
			text := strings.TrimSpace(r.Text)
			if text == "" {
				continue
			}
			if d, ok := newest[text]; !ok || r.Date > d {
				newest[text] = r.Date
			}
		}
	}
	out := make([]ruling, 0, len(newest))
	for text, date := range newest {
		out = append(out, ruling{Date: date, Text: text})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Date != out[j].Date {
			return out[i].Date < out[j].Date
		}
		return out[i].Text < out[j].Text
	})
	return out
}

func renderRulings(name string, rulings []ruling, footer string) string {
	lines := []string{fmt.Sprintf("Rulings for: %s (%d)", name, len(rulings)), ""}
	for _, r := range rulings {
		lines = append(lines, "- "+r.Date+": "+r.Text)
	}
	lines = append(lines, "", footer)
	return strings.Join(lines, "\n") + "\n"
}

// facesHaveOwnCards reports whether every face of a card is also a card in
// its own right, which is the case for reversible printings like "X // X".
func facesHaveOwnCards(faces []face, data map[string][]face) bool {
	for _, f := range faces {
		if f.FaceName == "" {
			return false
		}
		if _, ok := data[f.FaceName]; !ok {
			return false
		}
	}
	return true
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

// copyStatic copies every file in ./static to the site root. Files the build
// generates itself are written afterwards, so they always win on a name clash.
func copyStatic() []string {
	copied := []string{}
	entries, err := os.ReadDir(staticDir)
	if err != nil {
		fmt.Println("NOTE: no static/ folder found, so no extra pages were copied")
		return copied
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(staticDir, e.Name()))
		if err != nil {
			fail(err)
		}
		write(e.Name(), string(data))
		copied = append(copied, e.Name())
	}
	sort.Strings(copied)
	return copied
}

type sharedFace struct {
	faceNames map[string]bool
	cards     []string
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

	// 1. Decide which cards get a page. Reversible printings whose faces are
	// all cards in their own right add nothing, so they are skipped.
	var kept []string
	skippedReversible := 0
	for _, name := range sortedKeys(selected) {
		faces := selected[name]
		if len(faces) == 0 {
			continue
		}
		if faces[0].Layout == "reversible_card" && facesHaveOwnCards(faces, raw.Data) {
			skippedReversible++
			continue
		}
		kept = append(kept, name)
	}
	if len(kept) == 0 {
		fail(fmt.Errorf("no cards left after filtering; nothing to build"))
	}

	// 2. Give every card its own slug. When names collide, the Commander-legal
	// card keeps the plain slug and the rest get a numeric suffix.
	legal := func(name string) bool { return selected[name][0].Legalities["commander"] != "" }
	groups := map[string][]string{}
	for _, name := range kept {
		base := slugify(name)
		groups[base] = append(groups[base], name)
	}
	bases := make([]string, 0, len(groups))
	for base := range groups {
		bases = append(bases, base)
	}
	sort.Strings(bases)
	ownSlug := map[string]string{}
	slugOwner := map[string]string{}
	for _, base := range bases {
		members := groups[base]
		sort.SliceStable(members, func(i, j int) bool {
			li, lj := legal(members[i]), legal(members[j])
			if li != lj {
				return li
			}
			return members[i] < members[j]
		})
		ownSlug[members[0]] = base
		slugOwner[base] = members[0]
	}
	renamed := map[string]string{}
	for _, base := range bases {
		for _, name := range groups[base][1:] {
			for n := 2; ; n++ {
				candidate := base + "-" + strconv.Itoa(n)
				if _, taken := slugOwner[candidate]; !taken {
					ownSlug[name] = candidate
					slugOwner[candidate] = name
					renamed[name] = candidate
					break
				}
			}
		}
	}

	// 3. Face names get a page only where no card owns that slug. The check
	// uses every name in the data, so prototype builds behave like full ones.
	nameSlugs := map[string]bool{}
	for key := range raw.Data {
		nameSlugs[slugify(key)] = true
	}
	shared := map[string]*sharedFace{}
	for _, name := range kept {
		faces := selected[name]
		if faces[0].Layout == "reversible_card" {
			continue
		}
		counted := map[string]bool{}
		for _, f := range faces {
			if f.FaceName == "" {
				continue
			}
			alias := slugify(f.FaceName)
			if alias == ownSlug[name] {
				continue
			}
			if _, taken := slugOwner[alias]; taken || nameSlugs[alias] {
				continue
			}
			if shared[alias] == nil {
				shared[alias] = &sharedFace{faceNames: map[string]bool{}}
			}
			shared[alias].faceNames[f.FaceName] = true
			if !counted[alias] {
				counted[alias] = true
				shared[alias].cards = append(shared[alias].cards, name)
			}
		}
	}

	// 4. Write the pages.
	if err := os.MkdirAll(filepath.Join(outDir, "cards"), 0o755); err != nil {
		fail(err)
	}
	staticFiles := copyStatic()
	cardText := map[string]string{}
	nameSet := map[[2]string]bool{}
	var slimCards []slimCard
	rulingsPages := 0
	for _, name := range kept {
		faces := append([]face(nil), selected[name]...)
		sort.SliceStable(faces, func(i, j int) bool { return faces[i].Side < faces[j].Side })
		slug := ownSlug[name]
		rulings := collectRulings(faces)
		note := ""
		if len(rulings) > 0 {
			note = fmt.Sprintf("Rulings: %d, in cards/%s.rulings.txt", len(rulings), slug)
			write("cards/"+slug+".rulings.txt", renderRulings(name, rulings, footer))
			rulingsPages++
		}
		text := renderCard(name, faces, note, footer)
		cardText[name] = text
		write("cards/"+slug+".txt", text)
		nameSet[[2]string{name, slug}] = true

		sc := slimCard{Name: name, Slug: slug, summary: summarize(faces)}
		for _, f := range faces {
			sc.Faces = append(sc.Faces, slim(f))
		}
		slimCards = append(slimCards, sc)
	}

	aliases := make([]string, 0, len(shared))
	for alias := range shared {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	sharedFacePages := []string{}
	for _, alias := range aliases {
		sf := shared[alias]
		faceNames := make([]string, 0, len(sf.faceNames))
		for fn := range sf.faceNames {
			faceNames = append(faceNames, fn)
			nameSet[[2]string{fn, alias}] = true
		}
		sort.Strings(faceNames)
		if len(sf.cards) == 1 {
			write("cards/"+alias+".txt", cardText[sf.cards[0]])
			continue
		}
		lines := []string{
			"Name: " + strings.Join(faceNames, " / "),
			"This name is a face of more than one card. Open the page for the card you mean:",
		}
		for _, card := range sf.cards {
			lines = append(lines, fmt.Sprintf("- %s: cards/%s.txt", card, ownSlug[card]))
		}
		lines = append(lines, "", footer)
		write("cards/"+alias+".txt", strings.Join(lines, "\n")+"\n")
		sharedFacePages = append(sharedFacePages, alias)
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
		if names[i][0] != names[j][0] {
			return names[i][0] < names[j][0]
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
		faces := raw.Data[key]
		if len(faces) > 0 && faces[0].Layout == "reversible_card" && facesHaveOwnCards(faces, raw.Data) {
			continue
		}
		for _, f := range faces {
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
		BuiltAt:           time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		Mode:              map[bool]string{true: "full", false: "prototype"}[full],
		Cards:             len(kept),
		Pages:             len(kept) + len(shared),
		Names:             len(names),
		RulingsPages:      rulingsPages,
		GameChangers:      len(changers),
		SkippedReversible: skippedReversible,
		RenamedSlugs:      renamed,
		SharedFacePages:   sharedFacePages,
		StaticFiles:       staticFiles,
		MTGJSONVersion:    raw.Meta.Version,
		MTGJSONDate:       raw.Meta.Date,
		Source:            sourceURL,
		Missing:           missing,
	}
	infoJSON, _ := json.MarshalIndent(info, "", "  ")
	write("meta.json", string(infoJSON)+"\n")

	notes := append([]string(nil), usageNotes...)
	hasGuide := false
	for _, name := range staticFiles {
		hasGuide = hasGuide || name == "guide.txt"
	}
	if hasGuide {
		notes = append(notes, guideNote)
	}
	intro := fmt.Sprintf("Static Commander card data for deck reviews. Mode: %s. Cards: %d. Built %s from MTGJSON %s.",
		info.Mode, info.Cards, info.BuiltAt, info.MTGJSONVersion)
	files := append([]string{"game-changers.txt", "names.txt", "meta.json", "cards.json.gz", "llms.txt"}, staticFiles...)

	// Example links: only cards that are in this build, at their real slugs.
	slugFor := map[string]string{}
	for _, n := range names {
		slugFor[n[0]] = n[1]
	}
	type example struct{ name, note, path string }
	var examples []example
	for _, ex := range exampleCards {
		if slug, ok := slugFor[ex.name]; ok {
			examples = append(examples, example{ex.name, ex.note, "cards/" + slug + ".txt"})
		}
	}

	var tb strings.Builder
	tb.WriteString("# Commander card lookup\n\n" + intro + "\n\n## How to use this site\n\n")
	for i, note := range notes {
		fmt.Fprintf(&tb, "%d. %s\n", i+1, note)
	}
	if len(examples) > 0 {
		tb.WriteString("\n## Example cards\n\n")
		for _, ex := range examples {
			fmt.Fprintf(&tb, "- %s (%s): %s\n", ex.name, ex.note, ex.path)
		}
	}
	tb.WriteString("\n## Files\n\n")
	for _, f := range files {
		if f != "llms.txt" {
			tb.WriteString("- " + f + "\n")
		}
	}
	tb.WriteString("\n" + footer + "\n")
	write("llms.txt", tb.String())

	var hb strings.Builder
	hb.WriteString("<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\">" +
		"<title>Commander card lookup</title></head>\n<body>\n<h1>Commander card lookup</h1>\n")
	hb.WriteString("<p>" + html.EscapeString(intro) + "</p>\n<h2>How to use this site</h2>\n<ol>\n")
	for _, note := range notes {
		hb.WriteString("<li>" + html.EscapeString(note) + "</li>\n")
	}
	hb.WriteString("</ol>\n")
	if len(examples) > 0 {
		hb.WriteString("<h2>Example cards</h2>\n<ul>\n")
		for _, ex := range examples {
			fmt.Fprintf(&hb, "<li>%s (%s): <a href=\"%s\">%s</a></li>\n",
				html.EscapeString(ex.name), html.EscapeString(ex.note), ex.path, ex.path)
		}
		hb.WriteString("</ul>\n")
	}
	hb.WriteString("<h2>Files</h2>\n<ul>\n")
	for _, f := range files {
		fmt.Fprintf(&hb, "<li><a href=\"%s\">%s</a></li>\n", html.EscapeString(f), html.EscapeString(f))
	}
	hb.WriteString("</ul>\n")
	if !full {
		hb.WriteString("<h2>Prototype cards</h2>\n<ul>\n")
		for _, n := range names {
			fmt.Fprintf(&hb, "<li>%s: <a href=\"cards/%s.txt\">cards/%s.txt</a></li>\n",
				html.EscapeString(n[0]), n[1], n[1])
		}
		hb.WriteString("</ul>\n")
	}
	hb.WriteString("<p>" + html.EscapeString(footer) + "</p>\n</body></html>\n")
	write("index.html", hb.String())

	fmt.Println(string(infoJSON))
}
