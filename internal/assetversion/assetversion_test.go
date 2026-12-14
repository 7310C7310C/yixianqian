package assetversion

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestSumIsDeterministicAcrossMapOrder(t *testing.T) {
	a := fstest.MapFS{
		"b.css":       {Data: []byte("b")},
		"a.js":        {Data: []byte("a")},
		"dir/c.html":  {Data: []byte("c")},
		"dir/a.svg":   {Data: []byte("d")},
		"legacy/app":  {Data: []byte("e")},
		"legacy/app2": {Data: []byte("f")},
	}
	b := fstest.MapFS{
		"legacy/app2": {Data: []byte("f")},
		"dir/a.svg":   {Data: []byte("d")},
		"a.js":        {Data: []byte("a")},
		"legacy/app":  {Data: []byte("e")},
		"dir/c.html":  {Data: []byte("c")},
		"b.css":       {Data: []byte("b")},
	}
	gotA, err := Sum(a)
	if err != nil {
		t.Fatal(err)
	}
	gotB, err := Sum(b)
	if err != nil {
		t.Fatal(err)
	}
	if gotA != gotB {
		t.Fatalf("Sum depends on map order: %q != %q", gotA, gotB)
	}
	if len(gotA) != Length {
		t.Fatalf("Sum length = %d, want %d", len(gotA), Length)
	}
	if strings.ToLower(gotA) != gotA {
		t.Fatalf("Sum %q is not lowercase hex", gotA)
	}
}

func TestSumChangesWithPathOrContents(t *testing.T) {
	base := fstest.MapFS{"a.js": {Data: []byte("one")}}
	baseSum, err := Sum(base)
	if err != nil {
		t.Fatal(err)
	}

	changed := fstest.MapFS{"a.js": {Data: []byte("two")}}
	changedSum, err := Sum(changed)
	if err != nil {
		t.Fatal(err)
	}
	if changedSum == baseSum {
		t.Fatal("content change did not change Sum")
	}

	renamed := fstest.MapFS{"b.js": {Data: []byte("one")}}
	renamedSum, err := Sum(renamed)
	if err != nil {
		t.Fatal(err)
	}
	if renamedSum == baseSum {
		t.Fatal("path change did not change Sum")
	}
}

func TestSumSeparatesPathAndContents(t *testing.T) {
	// Without the NUL separator "ab"+"c" and "a"+"bc" would collide.
	a := fstest.MapFS{"ab": {Data: []byte("c")}}
	b := fstest.MapFS{"a": {Data: []byte("bc")}}
	sumA, err := Sum(a)
	if err != nil {
		t.Fatal(err)
	}
	sumB, err := Sum(b)
	if err != nil {
		t.Fatal(err)
	}
	if sumA == sumB {
		t.Fatal("path/content boundary is ambiguous")
	}
}

func TestSumSkipsCompressionSiblings(t *testing.T) {
	plain := fstest.MapFS{
		"app.css":       {Data: []byte("body{}")},
		"legacy/app.js": {Data: []byte("x")},
	}
	withCompressed := fstest.MapFS{
		"app.css":          {Data: []byte("body{}")},
		"app.css.gz":       {Data: []byte("compressed")},
		"app.css.br":       {Data: []byte("compressed")},
		"legacy/app.js":    {Data: []byte("x")},
		"legacy/app.js.gz": {Data: []byte("compressed")},
		"legacy/app.js.br": {Data: []byte("compressed")},
	}
	gotPlain, err := Sum(plain)
	if err != nil {
		t.Fatal(err)
	}
	gotCompressed, err := Sum(withCompressed)
	if err != nil {
		t.Fatal(err)
	}
	if gotPlain != gotCompressed {
		t.Fatalf(".gz/.br siblings changed Sum: %q != %q", gotPlain, gotCompressed)
	}
}

func TestSumEmptyTree(t *testing.T) {
	sum, err := Sum(fstest.MapFS{})
	if err != nil {
		t.Fatal(err)
	}
	if len(sum) != Length {
		t.Fatalf("Sum length = %d, want %d", len(sum), Length)
	}
}
