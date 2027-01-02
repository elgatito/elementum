package burst

import (
	"cmp"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/dlclark/regexp2"
)

// Burst's result filters (filtering.py): what a name must and must not contain, by the general options.

// The patterns of each resolution, lowest first: the highest one found in a name is its resolution.
var resolutions = []struct {
	id       string
	patterns []string
}{
	{"filter_240p", []string{`240[pр]`, `vhs\-?rip`}},
	{"filter_480p", []string{`480[pр]`, `xvid|dvd|dvdrip|hdtv|web\-(dl)?rip|iptv|sat\-?rip|tv\-?rip`}},
	{"filter_720p", []string{`720[pр]|1280x720`, `hd720p?|hd\-?rip|b[rd]rip`}},
	{"filter_1080p", []string{`1080[piр]|1920x1080`, `hd1080p?|fullhd|fhd|blu\W*ray|bd\W*remux`}},
	{"filter_2k", []string{`1440[pр]`, `2k`}},
	{"filter_4k", []string{`4k|2160[pр]|uhd`, `4k|hd4k`}},
	{"filter_music", []string{`mp3|flac|alac|ost|sound\-?track`}},
}

var releaseTypes = map[string]string{
	"filter_brrip": `brrip|bd\-?rip|blu\-?ray|bd\-?remux`, "filter_webdl": `web_?\-?dl|web\-?rip|dl\-?rip|yts`, "filter_hdrip": `hd\-?rip`,
	"filter_hdtv": `hd\-?tv`, "filter_dvd": `dvd|dvd\-?rip|vcd\-?rip`, "filter_dvdscr": `dvd\-?scr`, "filter_screener": `screener|scr`,
	"filter_3d": `3d`, "filter_telesync": `telesync|ts|telecine|tc|hdts`, "filter_cam": `cam|cam\-?rip|hd\-?cam`, "filter_tvrip": `tv\-?rip|sat\-?rip|dvb`,
	"filter_iptvrip": `iptv\-?rip`, "filter_vhsrip": `vhs\-?rip`, "filter_trailer": `trailer|трейлер|тизер`, "filter_workprint": `workprint`, "filter_line": `line`,
}

// filter checks the results of one search.
type filter struct {
	opts         General
	q            Query
	allowedRes   map[string]bool
	allRes       bool     // every resolution is allowed: nothing to check
	allow, deny  []string // release patterns
	require      []string
	minGB, maxGB float64
}

var listRe = regexp.MustCompile(`,\s?`)

func newFilter(opts General, q Query) *filter {
	f := &filter{opts: opts, q: q, allowedRes: map[string]bool{}, allRes: true}
	for _, r := range resolutions {
		if opts.on(r.id) {
			f.allowedRes[r.id] = true
			f.allow = append(f.allow, r.patterns...)
		} else {
			f.allRes = false
		}
	}
	ids := make([]string, 0, len(releaseTypes))
	for id := range releaseTypes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if opts.on(id) {
			f.allow = append(f.allow, releaseTypes[id])
		} else {
			f.deny = append(f.deny, releaseTypes[id])
		}
	}
	if opts.on("additional_filters") {
		list := func(id string) []string {
			if s := opts.text(id); s != "" {
				return listRe.Split(s, -1)
			}
			return nil
		}
		f.allow, f.deny, f.require = append(f.allow, list("accept")...), append(f.deny, list("block")...), list("require")
	}
	f.minGB, f.maxGB = opts.num("min_size"), opts.num("max_size")
	if kind := map[string]string{"movie": "movies", "season": "seasons", "episode": "episodes", "anime": "episodes"}[q.Method]; kind != "" && opts.on("separate_sizes") {
		f.minGB, f.maxGB = opts.num("min_size_"+kind), opts.num("max_size_"+kind)
	}
	if f.minGB > f.maxGB {
		f.minGB = f.maxGB - 1
	}
	return f
}

// notWord is what \W is in regexp2, and was in Burst: for Go's regexp Cyrillic letters are no part of a word.
const notWord = `[^\p{L}\p{Mn}\p{Nd}\p{Pc}]`

// What Go's regexp reads in another way than regexp2; only the keywords of a user can have it.
var otherInGoRe = regexp.MustCompile(`\\[a-zA-VX-Z0-9]|\[[^\]]*\\W`)

// keys compiles patterns for included, with regexp2 only if needed: it takes 3 times as long.
var keys = compiled[func(name string) bool]{compile: func(patterns string) (func(string) bool, error) {
	if !otherInGoRe.MatchString(patterns) {
		if re, err := regexp.Compile(strings.ReplaceAll(`\W(?:`+patterns+`)\W`, `\W`, notWord)); err == nil {
			return re.MatchString, nil
		}
	}
	re, err := regexp2.Compile(`\W(?:`+patterns+`)\W`, regexp2.None)
	return func(name string) bool { found, _ := re.MatchString(name); return found }, err
}}

// included reports whether a name has one of the patterns as a word of its own.
func included(name string, patterns []string) bool {
	if len(patterns) == 0 {
		return false
	}
	has := keys.get(strings.Join(patterns, "|"))
	return has != nil && has(" "+strings.ToLower(name)+" ")
}

// resolution returns the resolution of a name (480p when it names none) and its rank, lowest 0.
func resolution(name string) (string, int) {
	for rank := len(resolutions) - 1; rank >= 0; rank-- {
		if r := resolutions[rank]; included(name, r.patterns) {
			return r.id, rank
		}
	}
	return "filter_480p", 0
}

// verify reports whether a result passes the filters, and why not. title is the searched text for the
// definitions that ask for a name check ("" otherwise).
func (f *filter) verify(r Result, title string) (bool, string) {
	if r.Name == "" {
		return false, "empty name"
	}
	name := normalize(r.Name)
	if !f.allRes && f.opts.on("require_resolution") {
		if id, _ := resolution(name); !f.allowedRes[id] {
			return false, "resolution not allowed (" + id + ")"
		}
	}
	for _, word := range strings.Fields(title) {
		if !strings.Contains(name, word) {
			return false, "name mismatch"
		}
	}
	if f.opts.on("require_keywords") {
		for _, required := range f.require {
			if !included(name, []string{required}) {
				return false, "missing required keyword"
			}
		}
	}
	if f.opts.on("require_release_type") {
		if !included(name, f.allow) {
			return false, "missing release type keyword"
		}
		if included(name, f.deny) {
			return false, "blocked by release type keyword"
		}
	}
	if r.Size != "" && f.opts.on("require_size") {
		if b := sizeBytes(r.Size); b < f.minGB*1e9 || b > f.maxGB*1e9 {
			return false, "size out of range (" + r.Size + ")"
		}
	}
	if f.opts.on("require_episode") && (f.q.Method == "season" || f.q.Method == "episode") {
		episode := -1
		if f.q.Method == "episode" {
			episode = f.q.Episode
		}
		if !nameMatches(name, f.q.Season, episode) {
			return false, "other season or episode"
		}
	}
	return true, ""
}

var (
	sizeRe    = regexp.MustCompile(`([\d.]+)[\s\x{a0}]*([KMGTКМГТ]?)`)
	sizeUnits = map[string]float64{"": 1, "K": 1e3, "M": 1e6, "G": 1e9, "T": 1e12, "К": 1e3, "М": 1e6, "Г": 1e9, "Т": 1e12}
)

// sizeBytes reads "1.4 GB", "700 MB" or "1,4 ГБ"-like sizes with a K, M, G or T; 0 when it can't.
func sizeBytes(size string) float64 {
	s := strings.ToUpper(size)
	// "1,234.5" has a thousands comma, "1,4" and "1.234,5" a decimal one
	comma, point := strings.Index(s, ","), strings.Index(s, ".")
	switch {
	case comma > 0 && point > 0 && comma < point:
		s = strings.ReplaceAll(s, ",", "")
	case comma > 0 && point > 0:
		s = strings.ReplaceAll(strings.ReplaceAll(s, ".", ""), ",", ".")
	case comma > 0:
		s = strings.ReplaceAll(s, ",", ".")
	}
	m := sizeRe.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	n, _ := strconv.ParseFloat(m[1], 64)
	return n * sizeUnits[m[2]]
}

// ranked returns results ordered by the sort_by option, best first.
func (f *filter) ranked(results []Result) []Result {
	sortBy := int(f.opts.num("sort_by"))
	rank := func(r Result) float64 {
		switch sortBy {
		case 1:
			return float64(r.Seeds)
		case 2:
			return sizeBytes(r.Size)
		}
		_, res := resolution(normalize(r.Name))
		if sortBy == 0 {
			return float64(res)
		}
		return float64((r.Seeds + 1) * 3 * (res + 1)) // balanced
	}
	type item struct {
		Result
		rank float64
	}
	items := make([]item, len(results))
	for i, r := range results { // once for each: finding a resolution is slow
		items[i] = item{r, rank(r)}
	}
	slices.SortStableFunc(items, func(a, b item) int { return cmp.Compare(b.rank, a.rank) })
	out := make([]Result, len(items))
	for i := range items {
		out[i] = items[i].Result
	}
	return out
}

// best keeps a provider's results up to the limits, ordered by sort_by. Ready magnets have a limit of their own, as they
// cost no request. Each tracker that Torrentio names is a provider here, else a few well seeded ones take all places.
func (f *filter) best(results []Result) []Result {
	type kind struct {
		provider string
		magnet   bool
	}
	kept := map[kind]int{}
	return slices.DeleteFunc(f.ranked(results), func(r Result) bool {
		k, limit := kind{r.Provider, strings.HasPrefix(r.URI, "magnet")}, f.limit()
		if k.magnet {
			limit = max(int(f.opts.num("max_results_magnet")), 0)
		}
		kept[k]++
		return limit > 0 && kept[k] > limit
	})
}

// limit is how many results of a provider that need a request (a torrent file, a page) are kept, 0 for all.
func (f *filter) limit() int { return max(int(f.opts.num("max_results")), 0) }
