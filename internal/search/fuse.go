package search

import (
	"net/url"
	"sort"
	"strings"
)

// rrfK is the standard reciprocal rank fusion constant (Cormack et al.,
// 2009): it damps the weight of the very first ranks so that agreement
// between engines matters more than any single engine's top spot.
const rrfK = 60

// fuser merges ranked lists from several engines.
type fuser struct {
	byKey   map[string]*Result
	order   []string // first-seen order, for stable ties
	weights map[string]float64
}

func newFuser(weights map[string]float64) *fuser {
	return &fuser{byKey: map[string]*Result{}, weights: weights}
}

// weight is an engine's weight in the fusion (1 unless configured).
func (f *fuser) weight(engine string) float64 {
	if w, ok := f.weights[engine]; ok {
		return w
	}
	return 1
}

// add merges one engine's ranked list.
func (f *fuser) add(engine string, list []Result) {
	seen := map[string]bool{}
	rank := 0
	for _, item := range list {
		key := Key(item.URL)
		if key == "" || seen[key] {
			continue // an engine listing the same page twice counts once
		}
		seen[key] = true
		rank++
		existing, ok := f.byKey[key]
		if !ok {
			copyItem := item
			copyItem.Engines = nil
			copyItem.Ranks = map[string]int{}
			existing = &copyItem
			f.byKey[key] = existing
			f.order = append(f.order, key)
		} else {
			// Keep the most informative fields across engines.
			if len(item.Snippet) > len(existing.Snippet) {
				existing.Snippet = item.Snippet
			}
			if existing.Title == "" {
				existing.Title = item.Title
			}
			if existing.Published == nil {
				existing.Published = item.Published
			}
			if existing.Image == "" {
				existing.Image = item.Image
			}
			if strings.HasPrefix(item.URL, "https://") && !strings.HasPrefix(existing.URL, "https://") {
				existing.URL = item.URL
			}
		}
		if _, counted := existing.Ranks[engine]; !counted {
			existing.Ranks[engine] = rank
			existing.Engines = append(existing.Engines, engine)
			existing.Score += f.weight(engine) / float64(rrfK+rank)
		}
	}
}

// snapshot returns the fused list, best first, as fresh copies.
func (f *fuser) snapshot() []Result {
	out := make([]Result, 0, len(f.order))
	position := map[string]int{}
	for i, key := range f.order {
		item := *f.byKey[key]
		item.Engines = append([]string(nil), item.Engines...)
		ranks := make(map[string]int, len(item.Ranks))
		for engine, rank := range item.Ranks {
			ranks[engine] = rank
		}
		item.Ranks = ranks
		out = append(out, item)
		position[item.URL] = i
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return position[out[i].URL] < position[out[j].URL]
	})
	return out
}

// trackingParams are query parameters that never change a page's content.
var trackingParams = map[string]bool{
	"fbclid": true, "gclid": true, "dclid": true, "msclkid": true, "yclid": true,
	"mc_cid": true, "mc_eid": true, "igshid": true, "ref_src": true,
}

// Key identifies a page across engines: same scheme-less host (without
// "www."), path without trailing slash, and query without tracking
// parameters; the fragment is ignored. It returns "" for unusable URLs.
func Key(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	host = strings.TrimPrefix(host, "www.")
	if port := u.Port(); port != "" && port != "80" && port != "443" {
		host += ":" + port
	}
	path := u.EscapedPath()
	path = strings.TrimSuffix(path, "/")
	query := u.Query()
	for name := range query {
		if strings.HasPrefix(strings.ToLower(name), "utm_") || trackingParams[strings.ToLower(name)] {
			query.Del(name)
		}
	}
	key := host + path
	if encoded := query.Encode(); encoded != "" {
		key += "?" + encoded
	}
	return key
}
