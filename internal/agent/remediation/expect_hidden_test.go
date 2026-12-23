package remediation

import (
	"reflect"
	"testing"
)

func TestARevertDoesNotWaitForAHiddenValue(t *testing.T) {
	got := ExpectFromRevert([]DiffEntry{
		{Field: "web.env.DB_PASSWORD", From: "(hidden)"},
		{Field: "web.env.DB_TOKEN", From: "hunter2"}, // a row stored before the rule
		{Field: "web.args", From: `["--password=(hidden)"]`},
		{Field: "web.env.URL", From: "postgres://u:[REDACTED]@h/db"},
		{Field: "web.env.REF_TOKEN", From: "secret:db/old"},
		{Field: "web.image", From: "nginx:1"},
	})
	want := &ApplyExpectation{[]ExpectField{{"web.env.REF_TOKEN", "secret:db/old"}, {"web.image", "nginx:1"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
	if ExpectFromRevert([]DiffEntry{{Field: "web.env.DB_PASSWORD", From: "(hidden)"}}) != nil {
		t.Error("a diff of only hidden values expects nothing")
	}
}
