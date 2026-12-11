package intake

import (
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/nvlannasik/nightjar/pkg/slackx"
)

func msg(channel, threadTs, text string) slackx.Message {
	return slackx.Message{Channel: channel, ThreadTS: threadTs, Text: text}
}

func sortStrings(s []string) { slices.Sort(s) }

// roundMinutes is Math.max(1, Math.round(d / 60000)): JS rounds halves up.
func roundUnits(d time.Duration, unit time.Duration) int {
	return max(1, int(math.Floor(float64(d)/float64(unit)+0.5)))
}

func itoa(n int) string { return strconv.Itoa(n) }
