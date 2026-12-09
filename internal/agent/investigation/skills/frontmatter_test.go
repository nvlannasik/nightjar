package skills

import (
	"reflect"
	"strings"
	"testing"
)

var doc = strings.Join([]string{"---", "name: oomkilled", "description: A killed container", "when: oomkill", "---", "", "line one", "", "line two"}, "\n")

func TestFrontmatterParsesFlatBlockAndKeepsBody(t *testing.T) {
	fm, err := ParseFrontmatter(doc, "oomkilled.md")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"name": "oomkilled", "description": "A killed container", "when": "oomkill"}
	if !reflect.DeepEqual(fm.Keys, want) || fm.Body != "line one\n\nline two" {
		t.Fatalf("got %v %q", fm.Keys, fm.Body)
	}
	if !reflect.DeepEqual(fm.Order, []string{"name", "description", "when"}) {
		t.Fatalf("order %v", fm.Order)
	}
}

func TestFrontmatterSplitsOnFirstColonOnly(t *testing.T) {
	fm, err := ParseFrontmatter(strings.Join([]string{"---", "when: 5xx|http: 500", "---", "b"}, "\n"), "f.md")
	if err != nil || fm.Keys["when"] != "5xx|http: 500" {
		t.Fatalf("%v %v", fm.Keys, err)
	}
}

func TestFrontmatterCRLFParsesLikeLF(t *testing.T) {
	fm, err := ParseFrontmatter(strings.ReplaceAll(doc, "\n", "\r\n"), "f.md")
	if err != nil || fm.Keys["name"] != "oomkilled" || fm.Body != "line one\n\nline two" {
		t.Fatalf("%v %q %v", fm.Keys, fm.Body, err)
	}
}

func TestFrontmatterDashesInBodyStayInBody(t *testing.T) {
	fm, err := ParseFrontmatter(strings.Join([]string{"---", "name: x", "---", "before", "---", "after"}, "\n"), "f.md")
	if err != nil || fm.Body != "before\n---\nafter" {
		t.Fatalf("%q %v", fm.Body, err)
	}
}

func TestFrontmatterRejections(t *testing.T) {
	cases := []struct{ name, text, want string }{
		{"no opener", "name: x\n", `f.md: expected "---" on the first line`},
		{"unclosed", "---\nname: x\n", "f.md: frontmatter is not closed"},
		{"no colon", strings.Join([]string{"---", "name x", "---", "b"}, "\n"), `f.md: line 2 is not "key: value"`},
		{"duplicate", strings.Join([]string{"---", "name: a", "name: b", "---", "b"}, "\n"), `f.md: duplicate key "name"`},
	}
	for _, c := range cases {
		_, err := ParseFrontmatter(c.text, "f.md")
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err %v, want %q", c.name, err, c.want)
		}
	}
}
