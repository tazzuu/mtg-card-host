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
	PowerToughness string   `json:"powerTou
