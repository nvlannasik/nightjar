package api

import (
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
)

// The generated server does not check enum values, minimums or lengths; this does, before anything reaches SQL.
const (
	maxFilterBytes = 256
	maxPage        = 1000000 // a safe offset, as the TS dashboard's PAGE_MAX
)

var (
	errInvalidFilter = &apiError{http.StatusUnprocessableEntity, "invalid_filter", "a filter value is malformed", 0}
	clusterName      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`) // the cluster registry's own rule
)

// plainText reports whether v is a filter value Postgres can take: UTF-8, no NUL, bounded.
func plainText(v string) bool {
	if len(v) > maxFilterBytes || !utf8.ValidString(v) {
		return false
	}
	for i := range len(v) {
		if v[i] == 0 {
			return false
		}
	}
	return true
}

// maxQRunes is the free text's length in characters, as the contract's maxLength counts it.
const maxQRunes = 100

// validQ: UTF-8, no NUL, at most maxQRunes characters (the byte bound of the other filters would cut a short
// text in a wide script).
func validQ(v string) bool {
	return utf8.ValidString(v) && !strings.ContainsRune(v, 0) && utf8.RuneCountInString(v) <= maxQRunes
}

// text is an optional text filter; "" means no filter, as in the TS dashboard.
func text(p *string, ok *bool) *string {
	if p == nil || *p == "" {
		return nil
	}
	if !plainText(*p) {
		*ok = false
	}
	return p
}

// incidentFilter validates the list's query and maps it to the store's Filter.
func incidentFilter(p gen.ListIncidentsParams) (incidents.Filter, error) {
	ok := true
	f := incidents.Filter{From: p.From, To: p.To, Page: 1,
		Alertname: text(p.Alertname, &ok), Namespace: text(p.Namespace, &ok), Severity: text(p.Severity, &ok), Cluster: text(p.Cluster, &ok)}
	if f.Cluster != nil && !clusterName.MatchString(*f.Cluster) {
		ok = false
	}
	if p.Q != nil {
		f.Q = p.Q
		ok = ok && validQ(*p.Q)
	}
	if p.Page != nil {
		if *p.Page < 1 || *p.Page > maxPage {
			ok = false
		}
		f.Page = *p.Page
	}
	if p.Cause != nil {
		if *p.Cause < 1 {
			ok = false
		}
		f.Cause = p.Cause
	}
	if p.State != nil {
		if !p.State.Valid() {
			ok = false
		}
		state := string(*p.State)
		f.State = &state
	}
	if p.Verdict != nil {
		if !p.Verdict.Valid() {
			ok = false
		}
		v := string(*p.Verdict)
		f.Verdict = &v
	}
	if !ok {
		return incidents.Filter{}, errInvalidFilter
	}
	return f, nil
}
