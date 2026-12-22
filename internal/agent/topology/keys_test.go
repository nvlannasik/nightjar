package topology

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	// a literal prefix handed to the cache client: c.Set(ctx, "conv:"+id, ...)
	literalKey = regexp.MustCompile(`\.(?:Get|MGet|Set|SetNX|SetKeepTTL|Del|Exists|TTL|Scan)\(\s*ctx,\s*"([a-z_]+):`)
	// a prefix constant: keyConv = "conv", dedupPrefix = "dedup"
	prefixConst = regexp.MustCompile(`(?m)^\s*(?:const\s+)?(?:key|\w*[Pp]refix)\w*\s*=\s*"([a-z_]+)"`)
)

// The shipped sources are what is read, as a fixture would prove only that the regexes work. A prefix a
// writer uses that RedisKeys() does not list would be missing from the topology page with nothing failing;
// a listed one no writer uses would claim a key nothing writes.
func TestEveryCachePrefixInTheSourcesIsListedAndTheOtherWayRound(t *testing.T) {
	declared := map[string]bool{}
	for _, s := range RedisKeys() {
		declared[strings.TrimSuffix(s.Label, ":*")] = true
	}
	found := map[string]bool{}
	root := ".." // internal/agent
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		src := string(b)
		if !strings.Contains(src, `"github.com/nvlannasik/nightjar/pkg/cache"`) {
			return nil
		}
		for _, re := range []*regexp.Regexp{literalKey, prefixConst} {
			for _, m := range re.FindAllStringSubmatch(src, -1) {
				found[m[1]] = true
				if !declared[m[1]] {
					t.Errorf("%s: %q reaches the cache but is not in RedisKeys(), so the topology page will not list it", p, m[1])
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for p := range declared {
		if !found[p] {
			t.Errorf("RedisKeys() lists %q but no source writes it", p)
		}
	}
	if len(found) < 9 { // a negative control: a regex that matched nothing would pass silently
		t.Errorf("found only %d prefixes", len(found))
	}
}
