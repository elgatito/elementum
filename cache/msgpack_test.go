package cache

import (
	"reflect"
	"testing"

	"github.com/tinylib/msgp/msgp"
)

type word string

func (w *word) UnmarshalMsg(b []byte) (rest []byte, err error) {
	s, rest, err := msgp.ReadStringBytes(b)
	*w = word(s)
	return rest, err
}

// A damaged entry is an error. It neither takes all the memory nor leaves a part of the items.
func TestUnmarshalDamaged(t *testing.T) {
	var words []*word
	head := msgp.AppendUint64(nil, fingerprint(reflect.TypeOf(words)))
	one := msgp.AppendString(nil, "one")
	for name, b := range map[string][]byte{
		"4 billion items": append(msgp.AppendArrayHeader(head[:len(head):len(head)], 1<<32-1), one...),
		"cut":             append(msgp.AppendArrayHeader(head[:len(head):len(head)], 2), one...),
		"another type":    append(msgp.AppendArrayHeader(head[:len(head):len(head)], 2), append(one, 1)...),
	} {
		words = []*word{new(word)}
		if _, err := UnmarshalMsg(b, &words); err == nil || words != nil {
			t.Errorf("%s: %v, %d items left", name, err, len(words))
		}
	}
	if _, err := UnmarshalMsg(append(msgp.AppendArrayHeader(head, 1), one...), &words); err != nil || len(words) != 1 || *words[0] != "one" {
		t.Errorf("a good entry: %v, %v", words, err)
	}
}

func TestFingerprint(t *testing.T) {
	type before struct {
		Title string `json:"title"`
	}
	type after struct {
		Title string `json:"title"`
		Year  int    `json:"year"`
	}
	type retagged struct {
		Title string `json:"name"`
	}
	type node struct {
		Children []*node `json:"children"`
	}

	fp := func(v any) uint64 { return fingerprint(reflect.TypeOf(v)) }
	if fp(before{}) == fp(after{}) || fp(before{}) == fp(retagged{}) {
		t.Fatal("changed layout must change fingerprint")
	}
	if fp(before{}) != fp(&before{}) || fp([]before{}) != fp(&[]*before{}) {
		t.Fatal("pointers must not change fingerprint")
	}
	if fp(node{}) == 0 {
		t.Fatal("recursive type must have fingerprint")
	}
}
