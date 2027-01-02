package session

import (
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// RefSourceHerdrPaneToken is the source of a ref read from a token of the herdr
// pane a session runs in. Herdr does not say who wrote a token, so the source
// names the door it came through and not the writer.
const RefSourceHerdrPaneToken = "herdr_pane_token"

// RefReservedPrefix starts the names irrlicht itself writes to a pane. A ref
// never has one, so irrlicht does not read back what it wrote.
const RefReservedPrefix = "irr_"

// The limits of a session's refs. Names and the length of a value are those of
// a herdr 0.8.0 pane token.
const (
	MaxRefs        = 16
	MaxRefValueLen = 80
)

var refName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

// Ref is one label another program put on a session, such as the agent or the
// run that owns it (#2373).
type Ref struct {
	Value  string `json:"value"`
	Source string `json:"source"`
}

// Refs are a session's labels by name.
type Refs map[string]Ref

// RefPrefixes are the beginnings of the label names irrlicht takes over. None
// means that it takes over none.
type RefPrefixes []string

// DefaultRefPrefixes is the list of a daemon without a settings file.
func DefaultRefPrefixes() RefPrefixes { return RefPrefixes{"owner_"} }

// Validate reports the first prefix that cannot be used: one no label name can
// begin with (the empty one would match all of them), or one that lets in a name
// irrlicht writes itself.
func (p RefPrefixes) Validate() error {
	for _, prefix := range p {
		if !refName.MatchString(prefix) {
			return errors.New("a prefix has 1 to 32 letters, digits, _ or -")
		}
		if strings.HasPrefix(prefix, RefReservedPrefix) || strings.HasPrefix(RefReservedPrefix, prefix) {
			return errors.New("the names that begin with " + RefReservedPrefix + " are irrlicht's own")
		}
	}
	return nil
}

func (p RefPrefixes) match(name string) bool {
	return slices.ContainsFunc(p, func(prefix string) bool { return strings.HasPrefix(name, prefix) })
}

// RefsFrom takes the labels p names over from raw, as refs of source. What does
// not fit the limits is cut or left out; when there are too many, the names that
// sort first stay, so the same labels give the same refs every time.
func (p RefPrefixes) RefsFrom(source string, raw map[string]string) Refs {
	var out Refs
	for _, name := range slices.Sorted(maps.Keys(raw)) {
		value := cleanRefValue(raw[name])
		if value == "" || !refName.MatchString(name) || !p.match(name) {
			continue
		}
		if out == nil {
			out = Refs{}
		}
		out[name] = Ref{Value: value, Source: source}
		if len(out) == MaxRefs {
			break
		}
	}
	return out
}

func cleanRefValue(v string) string {
	v = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, v)
	if runes := []rune(v); len(runes) > MaxRefValueLen {
		v = string(runes[:MaxRefValueLen])
	}
	return strings.TrimSpace(v)
}

// WithSource returns r with every ref of source replaced by those in next.
func (r Refs) WithSource(source string, next Refs) Refs {
	out := maps.Clone(next)
	for name, ref := range r {
		if ref.Source == source {
			continue
		}
		if out == nil {
			out = Refs{}
		}
		out[name] = ref
	}
	return out
}

// OfSource returns the refs of source.
func (r Refs) OfSource(source string) Refs {
	out := maps.Clone(r)
	maps.DeleteFunc(out, func(_ string, ref Ref) bool { return ref.Source != source })
	return out
}

// Values returns r without the sources, and nil when r is empty.
func (r Refs) Values() map[string]string {
	if len(r) == 0 {
		return nil
	}
	out := make(map[string]string, len(r))
	for name, ref := range r {
		out[name] = ref.Value
	}
	return out
}

// RefFilter is the labels a cost row must have, all of them.
type RefFilter map[string]string

// ParseRefFilter reads filters of the form name:value. A name has no colon, so
// the first one ends it and a value may have more.
func ParseRefFilter(params []string) (RefFilter, error) {
	var out RefFilter
	for _, param := range params {
		name, value, _ := strings.Cut(param, ":")
		if value == "" || !refName.MatchString(name) {
			return nil, errors.New("use ref=<name>:<value>")
		}
		if have, twice := out[name]; twice && have != value {
			return nil, errors.New("one label cannot have two values: " + name)
		}
		if out == nil {
			out = RefFilter{}
		}
		out[name] = value
	}
	return out, nil
}

// Match reports whether labels, by name, have every one of f. An empty filter
// matches everything; any other matches nothing that has no labels.
func (f RefFilter) Match(labels map[string]string) bool {
	for name, value := range f {
		if labels[name] != value {
			return false
		}
	}
	return true
}

// Strings is f in the form ParseRefFilter reads, sorted.
func (f RefFilter) Strings() []string {
	out := make([]string, 0, len(f))
	for name, value := range f {
		out = append(out, name+":"+value)
	}
	slices.Sort(out)
	return out
}
