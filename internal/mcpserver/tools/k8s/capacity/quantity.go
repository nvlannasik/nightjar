// Package capacity ports devops-mcp-server/src/tools/capacity: k8s_recommend_resources (the one
// tool that joins the API server and Prometheus), k8s_find_unused_resources and k8s_node_pods.
package capacity

import (
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
)

var (
	cpuRe = regexp.MustCompile(`^(\d+(?:\.\d+)?)(m|u|n)?$`)
	memRe = regexp.MustCompile(`^(\d+(?:\.\d+)?)(Ki|Mi|Gi|Ti|Pi|Ei|k|M|G|T|P|E)?$`)
)

var memUnits = map[string]float64{
	"": 1, "k": 1e3, "M": 1e6, "G": 1e9, "T": 1e12, "P": 1e15, "E": 1e18,
	"Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "Ti": 1 << 40, "Pi": 1 << 50, "Ei": 1 << 60,
}

// parseCPU is a Kubernetes quantity in cores ("100m" = 0.1); nil when absent or unparseable.
func parseCPU(q string) *float64 {
	m := cpuRe.FindStringSubmatch(strings.TrimSpace(q))
	if q == "" || m == nil {
		return nil
	}
	n, _ := strconv.ParseFloat(m[1], 64)
	switch m[2] {
	case "m":
		n /= 1e3
	case "u":
		n /= 1e6
	case "n":
		n /= 1e9
	}
	return &n
}

// parseMem is a Kubernetes quantity in bytes ("512Mi", "7100476Ki"); nil when absent or unparseable.
// Kilo is the suffix whose case differs: a `[EPTGMk]i?` class rejected "Ki" (2026-11-10).
func parseMem(q string) *float64 {
	m := memRe.FindStringSubmatch(strings.TrimSpace(q))
	if q == "" || m == nil {
		return nil
	}
	n, _ := strconv.ParseFloat(m[1], 64)
	n *= memUnits[m[2]]
	return &n
}

// Every product that feeds a sum below is wrapped in float64(): the Go spec lets arm64 fuse
// x*y+z into one FMA, which rounds once where JavaScript rounds twice, and a recommendation's last
// digits (41913412 vs 41913412.00000004) are then not the ones TypeScript printed. An explicit
// conversion is what the spec says prevents the fusion.

// eps is not cosmetic: 1 - 0.1*1.15 lands on 0.8850000000000001, and a bare ceil turns that into 886m.
const eps = 1e-9

// num prints a float the way a JS template literal does for the integers used here.
func num(v float64) string {
	if v == 0 {
		v = 0 // -0 prints "0" in JS
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// fmtCPU is always millicores, floored at 10m: it sizes requests, and nothing is requested below that.
func fmtCPU(cores float64) string { return num(math.Max(10, math.Ceil(float64(cores*1000)-eps))) + "m" }

// fmtMem is always MiB, floored at 32Mi.
func fmtMem(bytes float64) string { return num(math.Max(32, math.Ceil(bytes/1024/1024-eps))) + "Mi" }

// jsRound is Math.round: halves go up.
func jsRound(x float64) float64 { return math.Floor(x + 0.5) }

// mi, milli: nil stays null; node-pods rounds where fmtMem/fmtCPU floor and ceil.
func mi(b *float64) *string {
	if b == nil {
		return nil
	}
	s := num(jsRound(*b/1048576)) + "Mi"
	return &s
}

func milli(c *float64) *string {
	if c == nil {
		return nil
	}
	s := num(jsRound(float64(*c*1000))) + "m"
	return &s
}

func miOf(b float64) string { return *mi(&b) }

func milliOf(c float64) string { return *milli(&c) }

// pct is `whole ? Math.round(part/whole*1000)/10 : null`.
func pct(part float64, whole *float64) *float64 {
	if whole == nil || *whole == 0 {
		return nil
	}
	v := jsRound(float64(part / *whole * 1000)) / 10
	return &v
}

// toFixed1 is Number.prototype.toFixed(1): the EXACT binary value rounded half up, so 0.15
// (really 0.1499...) gives "0.1" and 0.25 gives "0.3". strconv would round that tie to even.
func toFixed1(x float64) string {
	ten := new(big.Float).SetPrec(200).SetFloat64(x)
	ten.Mul(ten, big.NewFloat(10))
	ten.Add(ten, big.NewFloat(0.5))
	n, _ := ten.Int(nil) // truncation == floor for the non-negative sizes this prints
	s := n.String()
	if len(s) < 2 {
		s = "0" + s
	}
	return s[:len(s)-1] + "." + s[len(s)-1:]
}
