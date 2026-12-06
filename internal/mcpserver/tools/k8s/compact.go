package k8s

import (
	"encoding/json"
	"unicode/utf16"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

// CompactRow is one object of a generic list, trimmed so a big list does not flood the context.
// The Ready condition is the near-universal health signal (Flux, cert-manager, ...); Since is when
// it last changed (an object "not Ready since 9 Nov" is mid-rollout, or one Flux gave up on weeks
// ago); Suspended marks an object someone paused on purpose, present only when true.
type CompactRow struct {
	Name      string  `json:"name,omitempty"`
	Namespace string  `json:"namespace,omitempty"`
	Ready     *string `json:"ready,omitempty"`
	Message   *string `json:"message,omitempty"`
	Since     *string `json:"since,omitempty"`
	Suspended *bool   `json:"suspended,omitempty"`
	Age       *string `json:"age,omitempty"`
}

type crItem struct {
	Metadata struct {
		Name, Namespace   string
		CreationTimestamp *string `json:"creationTimestamp"`
	}
	Spec   struct{ Suspend any }
	Status struct {
		Conditions []struct {
			Type               string
			Status, Message    *string
			LastTransitionTime *string `json:"lastTransitionTime"`
		}
	}
}

// CompactCustomResources is compactCustomResources. typed says the list was a kind client-node
// has a model for, whose date-times it hands back as Dates (printed with milliseconds); a custom
// resource's strings pass through as the API wrote them.
func CompactCustomResources(items []json.RawMessage, typed bool) ([]CompactRow, error) {
	date := func(s *string) *string {
		if s == nil || *s == "" || !typed {
			return s
		}
		iso := mcpserver.ISOFromMillis(mcpserver.ParseJSDate(*s))
		return &iso
	}
	rows := make([]CompactRow, 0, len(items))
	for _, raw := range items {
		var it crItem
		if err := json.Unmarshal(raw, &it); err != nil {
			return nil, err
		}
		row := CompactRow{Name: it.Metadata.Name, Namespace: it.Metadata.Namespace, Age: date(it.Metadata.CreationTimestamp)}
		for _, c := range it.Status.Conditions {
			if c.Type != "Ready" {
				continue
			}
			row.Ready = c.Status
			row.Message = sliceUTF16(c.Message, 200)
			row.Since = date(c.LastTransitionTime)
			break
		}
		if b, _ := it.Spec.Suspend.(bool); b {
			row.Suspended = &b
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// sliceUTF16 is s.slice(0, n): n UTF-16 code units (a pair cut in half is dropped, not printed).
func sliceUTF16(s *string, n int) *string {
	if s == nil {
		return nil
	}
	u := utf16.Encode([]rune(*s))
	if len(u) <= n {
		return s
	}
	u = u[:n]
	if last := u[n-1]; last >= 0xD800 && last < 0xDC00 {
		u = u[:n-1]
	}
	out := string(utf16.Decode(u))
	return &out
}

// JSSlice is s.slice(0, n) for a string.
func JSSlice(s string, n int) string { return *sliceUTF16(&s, n) }
