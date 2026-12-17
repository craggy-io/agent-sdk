package flow

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	starjson "go.starlark.net/lib/json"
	sl "go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// Builtins are the built-ins a host gives every flow script beside its own
// call: struct, json, base64 (Base64) and dedup (DedupModule: clusters and
// nearest). Lib needs them all;
// a host adds what else it offers (call, pipeline) to a copy.
func Builtins() sl.StringDict {
	return sl.StringDict{
		"struct": sl.NewBuiltin("struct", starlarkstruct.Make),
		"json":   starjson.Module,
		"base64": Base64,
		"dedup":  DedupModule,
	}
}

// MaxDedupPairs bounds the vector comparisons one dedup makes: every new
// row against every new row before it and every prior row, so n new rows
// and p prior ones compare n(n-1)/2 + n·p pairs. 12.5 million is about
// 5,000 new rows alone, or 2,000 new against 5,000 prior. A dedup over
// more refuses rather than run for minutes; keys and text matching have
// no such bound (they are hashed, linear in the rows).
const MaxDedupPairs = 12_500_000

// DedupModule is the module flow.dedup runs on, in Go because comparing
// embeddings in Starlark would take hours:
//
//	dedup.clusters(rows, prior, keys = "", text = "", vector = "", threshold = 0.9) -> list
//
// It clusters rows (dicts) transitively: two rows join when any keys field
// has an equal non-empty normalised value in both (NormalizeKey), when
// their text fields normalise to the same text (NormalizeText), or when
// the cosine of their vector fields is at least threshold. A field name
// may be a dotted path into nested dicts, and a keys field holding a list
// joins on each of its values. A new row that joins a prior row's cluster
// takes that cluster's id (the prior row's "cluster" field, or the id
// derived from it when it has none); prior rows sharing a cluster id are
// one cluster. Prior rows are never compared with each other by vector,
// nor emitted.
//
// It returns one dict per cluster with a new row in it, in the order of
// each cluster's first new row: that row's fields, then
//
//	cluster  the cluster's stable id (see clusterID)
//	members  each new row merged into it, in order, by its identity: its
//	         first non-empty keys value as written, else its _key, else
//	         "#<index in rows>" (identities, not whole rows, keep it small)
//	new      false when it joined a prior cluster, else true
//	_keys    every member's lineage keys (_keys, _key), sorted, when any
var DedupModule = &starlarkstruct.Module{Name: "dedup", Members: sl.StringDict{
	"clusters": sl.NewBuiltin("dedup.clusters", dedupClusters),
	"nearest":  sl.NewBuiltin("dedup.nearest", dedupNearest),
}}

// MaxNearestProducts bounds the multiplications one dedup.nearest makes
// (vectors × against × dimensions): 2 billion is about 1,300 vectors
// against 1,000 of 1,536 dimensions, a few seconds.
const MaxNearestProducts = 2_000_000_000

// dedupNearest is
//
//	dedup.nearest(vectors, against, k = 1) -> list
//
// for each of vectors (each a list of numbers), the k of against it is
// closest to by cosine, closest first, as (index in against, cosine)
// tuples: in Go, because a cosine over embeddings in Starlark costs tens of
// thousands of steps a pair. A zero vector, or one of no length, is close
// to nothing; vectors of different lengths are compared over the shorter.
func dedupNearest(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
	var vectors, against sl.Value
	k := 1
	if err := sl.UnpackArgs(b.Name(), args, kwargs, "vectors", &vectors, "against", &against, "k?", &k); err != nil {
		return nil, err
	}
	if k < 1 {
		return nil, fmt.Errorf("%s: k is at least 1, not %d", b.Name(), k)
	}
	vs, err := unitVectors(b.Name(), "vectors", vectors)
	if err != nil {
		return nil, err
	}
	as, err := unitVectors(b.Name(), "against", against)
	if err != nil {
		return nil, err
	}
	var products int64
	for _, v := range vs {
		for _, a := range as {
			products += int64(min(len(v), len(a)))
		}
	}
	if products > MaxNearestProducts {
		return nil, fmt.Errorf("%s: %d vectors against %d is more than one call compares (%d products at most)", b.Name(), len(vs), len(as), MaxNearestProducts)
	}
	type hit struct {
		i int
		c float64
	}
	out := make([]sl.Value, len(vs))
	for vi, v := range vs {
		var hits []hit
		if v != nil {
			for ai, a := range as {
				if a == nil {
					continue
				}
				var c float64
				for i := range min(len(v), len(a)) {
					c += v[i] * a[i]
				}
				hits = append(hits, hit{ai, c})
			}
		}
		sort.SliceStable(hits, func(i, j int) bool { return hits[i].c > hits[j].c })
		row := make([]sl.Value, 0, min(k, len(hits)))
		for _, h := range hits[:min(k, len(hits))] {
			row = append(row, sl.Tuple{sl.MakeInt(h.i), sl.Float(h.c)})
		}
		out[vi] = sl.NewList(row)
	}
	return sl.NewList(out), nil
}

// unitVectors is a list of vectors, each scaled to length 1; nil for a
// zero one.
func unitVectors(fn, what string, v sl.Value) ([][]float64, error) {
	it, ok := v.(sl.Indexable)
	if !ok {
		return nil, fmt.Errorf("%s: %s is a %s, not a list of vectors", fn, what, v.Type())
	}
	out := make([][]float64, it.Len())
	for i := range out {
		row := sl.NewDict(1)
		_ = row.SetKey(sl.String("v"), it.Index(i))
		u, err := unitVector(row, "v")
		if err != nil {
			return nil, fmt.Errorf("%s: %s[%d]: %v", fn, what, i, err)
		}
		out[i] = u
	}
	return out, nil
}

func dedupClusters(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
	var rows, prior sl.Value = sl.NewList(nil), sl.NewList(nil)
	var keys, text, vector string
	threshold := sl.Value(sl.Float(0.9))
	if err := sl.UnpackArgs(b.Name(), args, kwargs, "rows", &rows, "prior?", &prior, "keys?", &keys, "text?", &text, "vector?", &vector, "threshold?", &threshold); err != nil {
		return nil, err
	}
	t, ok := sl.AsFloat(threshold)
	if !ok || t <= 0 || t > 1 {
		return nil, fmt.Errorf("%s: threshold is a number above 0 and at most 1, not %s", b.Name(), threshold)
	}
	newRows, err := dictList(b.Name(), "rows", rows)
	if err != nil {
		return nil, err
	}
	priorRows, err := dictList(b.Name(), "prior", prior)
	if err != nil {
		return nil, err
	}
	d := deduper{keys: splitFields(keys), text: strings.TrimSpace(text), vector: strings.TrimSpace(vector), threshold: t}
	out, err := d.run(newRows, priorRows)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", b.Name(), err)
	}
	return out, nil
}

// dictList is a list (or tuple, or None) of dicts.
func dictList(fn, name string, v sl.Value) ([]*sl.Dict, error) {
	if v == sl.None {
		return nil, nil
	}
	it, ok := v.(sl.Indexable)
	if !ok {
		return nil, fmt.Errorf("%s: %s is a list of rows, not a %s", fn, name, v.Type())
	}
	out := make([]*sl.Dict, it.Len())
	for i := range out {
		d, ok := it.Index(i).(*sl.Dict)
		if !ok {
			return nil, fmt.Errorf("%s: %s[%d] is a %s, not a row (a dict)", fn, name, i, it.Index(i).Type())
		}
		out[i] = d
	}
	return out, nil
}

func splitFields(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

type deduper struct {
	keys      []string
	text      string
	vector    string
	threshold float64
}

// run clusters prior rows (indices 0..p-1) and new rows (p..) together.
func (d deduper) run(newRows, priorRows []*sl.Dict) (*sl.List, error) {
	p := len(priorRows)
	all := append(append([]*sl.Dict{}, priorRows...), newRows...)
	uf := newUnionFind(len(all))

	// Identity values: one map for every keys field (a value joins only
	// the same field's), one for text, and prior cluster ids.
	seen := map[string]int{}
	join := func(token string, i int) {
		if j, ok := seen[token]; ok {
			uf.union(i, j)
		} else {
			seen[token] = i
		}
	}
	for i, row := range all {
		if i < p {
			if c := priorCluster(row); c != "" {
				join("cluster\x00"+c, i)
			}
		}
		for _, f := range d.keys {
			for _, v := range fieldStrings(row, f) {
				if n := NormalizeKey(v); n != "" {
					join("key\x00"+f+"\x00"+n, i)
				}
			}
		}
		if d.text != "" {
			if n := NormalizeText(firstString(row, d.text)); n != "" {
				join("text\x00"+n, i)
			}
		}
	}
	if d.vector != "" {
		if err := d.joinVectors(all, p, uf); err != nil {
			return nil, err
		}
	}

	// Every cluster with a new row in it, by its first new row.
	type cluster struct {
		first   int // index into all
		prior   int // its first prior row, or -1
		members []int
	}
	byRoot := map[int]*cluster{}
	var order []*cluster
	for i := p; i < len(all); i++ {
		r := uf.find(i)
		c, ok := byRoot[r]
		if !ok {
			c = &cluster{first: i, prior: -1}
			if r < p {
				c.prior = r // a root is its cluster's lowest index
			}
			byRoot[r] = c
			order = append(order, c)
		}
		c.members = append(c.members, i)
	}

	// Ids: a matched prior's, else derived; never one another cluster
	// (or an unmatched prior row) already holds.
	used := map[string]bool{}
	for _, row := range priorRows {
		if c := priorCluster(row); c != "" {
			used[c] = true
		}
	}
	ids := make([]string, len(order))
	for k, c := range order {
		if c.prior >= 0 {
			ids[k] = priorCluster(all[c.prior])
			if ids[k] == "" {
				ids[k] = d.clusterID(all[c.prior])
			}
			used[ids[k]] = true
		}
	}
	for k, c := range order {
		if c.prior >= 0 {
			continue
		}
		base := d.clusterID(all[c.first])
		id := base
		for n := 2; used[id]; n++ {
			id = base + "~" + strconv.Itoa(n)
		}
		used[id] = true
		ids[k] = id
	}

	out := make([]sl.Value, len(order))
	for k, c := range order {
		first := all[c.first]
		row := sl.NewDict(first.Len() + 4)
		for _, kv := range first.Items() {
			if err := row.SetKey(kv[0], kv[1]); err != nil {
				return nil, err
			}
		}
		members := make([]sl.Value, len(c.members))
		var lineage []string
		for m, i := range c.members {
			members[m] = sl.String(d.identity(all[i], i-p))
			for _, key := range lineageKeys(all[i]) {
				if !contains(lineage, key) {
					lineage = append(lineage, key)
				}
			}
		}
		_ = row.SetKey(sl.String("cluster"), sl.String(ids[k]))
		_ = row.SetKey(sl.String("members"), sl.NewList(members))
		_ = row.SetKey(sl.String("new"), sl.Bool(c.prior < 0))
		if len(lineage) > 0 {
			sort.Strings(lineage)
			keys := make([]sl.Value, len(lineage))
			for i, key := range lineage {
				keys[i] = sl.String(key)
			}
			_ = row.SetKey(sl.String("_keys"), sl.NewList(keys))
		}
		out[k] = row
	}
	return sl.NewList(out), nil
}

// joinVectors joins every new row whose vector's cosine with a new row
// before it, or with a prior row, reaches the threshold.
func (d deduper) joinVectors(all []*sl.Dict, p int, uf *unionFind) error {
	n := len(all) - p
	if pairs := n*(n-1)/2 + n*p; pairs > MaxDedupPairs {
		return fmt.Errorf("%d rows against %d prior rows is %d vector comparisons, over the %d one dedup makes (about 5,000 rows): dedup fewer rows by vector, or by keys or text, which have no bound", n, p, pairs, MaxDedupPairs)
	}
	vecs := make([][]float64, len(all))
	dim := -1
	for i, row := range all {
		v, err := unitVector(row, d.vector)
		if err != nil {
			return fmt.Errorf("row %d: %v", i, err)
		}
		if v == nil {
			continue
		}
		if dim < 0 {
			dim = len(v)
		} else if len(v) != dim {
			return fmt.Errorf("%s holds vectors of %d and %d numbers: embed every row with one model", d.vector, dim, len(v))
		}
		vecs[i] = v
	}
	for i := p; i < len(all); i++ {
		a := vecs[i]
		if a == nil {
			continue
		}
		for j := 0; j < i; j++ {
			b := vecs[j]
			if b == nil || uf.find(i) == uf.find(j) {
				continue
			}
			var dot float64
			for k := range a {
				dot += a[k] * b[k]
			}
			if dot >= d.threshold {
				uf.union(i, j)
			}
		}
	}
	return nil
}

// unitVector is a row's vector scaled to length 1; nil when the row has
// none, or a zero one.
func unitVector(row *sl.Dict, field string) ([]float64, error) {
	v, ok := fieldValue(row, field)
	if !ok || v == sl.None {
		return nil, nil
	}
	it, ok := v.(sl.Indexable)
	if !ok {
		return nil, fmt.Errorf("%s is a %s, not a vector (a list of numbers)", field, v.Type())
	}
	out := make([]float64, it.Len())
	var norm float64
	for i := range out {
		f, ok := sl.AsFloat(it.Index(i))
		if !ok {
			return nil, fmt.Errorf("%s[%d] is a %s, not a number", field, i, it.Index(i).Type())
		}
		out[i] = f
		norm += f * f
	}
	if norm == 0 {
		return nil, nil
	}
	norm = math.Sqrt(norm)
	for i := range out {
		out[i] /= norm
	}
	return out, nil
}

// clusterID is the id a cluster takes from its first row: "<field>:<value>"
// for its first non-empty keys value (normalised), else "text:" and 16 hex
// digits of the SHA-256 of its normalised text, else "row:" and those of
// its fields (but _-prefixed ones and the vector).
func (d deduper) clusterID(row *sl.Dict) string {
	for _, f := range d.keys {
		for _, v := range fieldStrings(row, f) {
			if n := NormalizeKey(v); n != "" {
				return f + ":" + n
			}
		}
	}
	if d.text != "" {
		if n := NormalizeText(firstString(row, d.text)); n != "" {
			return "text:" + shortHash(n)
		}
	}
	plain := sl.NewDict(row.Len())
	for _, kv := range row.Items() {
		if k, ok := kv[0].(sl.String); ok && (strings.HasPrefix(string(k), "_") || string(k) == d.vector) {
			continue
		}
		_ = plain.SetKey(kv[0], kv[1])
	}
	return "row:" + shortHash(plain.String())
}

// identity is how members names a new row: its first non-empty keys
// value as written, else its _key, else its index among the new rows.
func (d deduper) identity(row *sl.Dict, i int) string {
	for _, f := range d.keys {
		for _, v := range fieldStrings(row, f) {
			if strings.TrimSpace(v) != "" {
				return v
			}
		}
	}
	if k := firstString(row, "_key"); k != "" {
		return k
	}
	return "#" + strconv.Itoa(i)
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

func priorCluster(row *sl.Dict) string {
	return strings.TrimSpace(firstString(row, "cluster"))
}

// lineageKeys are the input keys a row came from: its _keys, else its _key.
func lineageKeys(row *sl.Dict) []string {
	if v, ok := fieldValue(row, "_keys"); ok {
		if strs := scalars(v); len(strs) > 0 {
			return strs
		}
	}
	if k := firstString(row, "_key"); k != "" {
		return []string{k}
	}
	return nil
}

// fieldValue follows a dotted path into nested dicts.
func fieldValue(row *sl.Dict, path string) (sl.Value, bool) {
	var v sl.Value = row
	for _, part := range strings.Split(path, ".") {
		d, ok := v.(*sl.Dict)
		if !ok {
			return nil, false
		}
		got, found, _ := d.Get(sl.String(part))
		if !found {
			return nil, false
		}
		v = got
	}
	return v, true
}

// fieldStrings are a field's values as text: one, or a list's each.
func fieldStrings(row *sl.Dict, path string) []string {
	v, ok := fieldValue(row, path)
	if !ok {
		return nil
	}
	return scalars(v)
}

func firstString(row *sl.Dict, path string) string {
	if s := fieldStrings(row, path); len(s) > 0 {
		return s[0]
	}
	return ""
}

// scalars are a value's strings and numbers as text; a list's each.
func scalars(v sl.Value) []string {
	switch x := v.(type) {
	case sl.String:
		return []string{string(x)}
	case sl.Int, sl.Float:
		return []string{x.String()}
	case *sl.List, sl.Tuple:
		it := x.(sl.Indexable)
		var out []string
		for i := 0; i < it.Len(); i++ {
			switch e := it.Index(i).(type) {
			case sl.String:
				out = append(out, string(e))
			case sl.Int, sl.Float:
				out = append(out, e.String())
			}
		}
		return out
	}
	return nil
}

var (
	doiPrefixes   = []string{"https://doi.org/", "http://doi.org/", "https://dx.doi.org/", "http://dx.doi.org/", "doi:"}
	arxivPrefixes = []string{"https://arxiv.org/abs/", "http://arxiv.org/abs/", "https://arxiv.org/pdf/", "http://arxiv.org/pdf/", "arxiv:"}
	// arxivVersioned is an arXiv id with its version: new style
	// (2101.00001v2) or old (hep-th/9901001v1, math.AG/0101001v3).
	arxivVersioned = regexp.MustCompile(`^(\d{4}\.\d{4,5}|[a-z][a-z-]*(\.[a-z]{2})?/\d{7})v\d+$`)
)

// NormalizeKey is an identity value as dedup compares it: trimmed and
// lower-cased, a DOI without its https://doi.org/ (or dx.doi.org, or doi:)
// prefix, and an arXiv id without its arxiv.org/abs/ (or /pdf/, or
// arxiv:) prefix, .pdf suffix and trailing version (2101.00001v2 is
// 2101.00001).
func NormalizeKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, p := range doiPrefixes {
		if rest, ok := strings.CutPrefix(s, p); ok {
			return strings.TrimSpace(rest)
		}
	}
	for _, p := range arxivPrefixes {
		if rest, ok := strings.CutPrefix(s, p); ok {
			s = strings.TrimSuffix(strings.TrimSpace(rest), ".pdf")
			break
		}
	}
	if arxivVersioned.MatchString(s) {
		s = s[:strings.LastIndexByte(s, 'v')]
	}
	return s
}

// NormalizeText is a text as dedup compares it: lower-cased, with every
// run of punctuation and white space one space, trimmed.
func NormalizeText(s string) string {
	var b strings.Builder
	gap := false
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if gap && b.Len() > 0 {
				b.WriteByte(' ')
			}
			gap = false
			b.WriteRune(r)
		} else {
			gap = true
		}
	}
	return b.String()
}

// unionFind keeps each set's root at its lowest index.
type unionFind struct{ parent []int }

func newUnionFind(n int) *unionFind {
	uf := &unionFind{parent: make([]int, n)}
	for i := range uf.parent {
		uf.parent[i] = i
	}
	return uf
}

func (u *unionFind) find(i int) int {
	for u.parent[i] != i {
		u.parent[i] = u.parent[u.parent[i]]
		i = u.parent[i]
	}
	return i
}

func (u *unionFind) union(a, b int) {
	ra, rb := u.find(a), u.find(b)
	if ra == rb {
		return
	}
	if rb < ra {
		ra, rb = rb, ra
	}
	u.parent[rb] = ra
}

// dedupProblems are what is wrong with a dedup step's own arguments.
func dedupProblems(s *Step) []string {
	var out []string
	if len(splitFields(s.String("keys"))) == 0 && strings.TrimSpace(s.String("text")) == "" && strings.TrimSpace(s.String("vector")) == "" {
		out = append(out, "a dedup needs keys, text or vector: what makes two items the same")
	}
	if v, ok := s.Get("threshold"); ok {
		var t float64
		switch x := v.(type) {
		case int64:
			t = float64(x)
		case float64:
			t = x
		default:
			out = append(out, "threshold is a number")
			return out
		}
		if t <= 0 || t > 1 {
			out = append(out, fmt.Sprintf("threshold %g is a cosine above 0 and at most 1", t))
		}
	}
	return out
}
