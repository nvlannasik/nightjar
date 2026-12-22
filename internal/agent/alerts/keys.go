package alerts

import "github.com/nvlannasik/nightjar/pkg/cache"

// Keys is every prefix this package writes: dedup, in-flight and resume.
var Keys = []cache.KeySpace{
	{Prefix: dedupPrefix, Holds: "alert fingerprints already claimed, 12h"},
	{Prefix: inflightPrefix, Holds: "alert investigations still running, per thread, 15m"},
	{Prefix: resumePrefix, Holds: "alert investigations a shutdown cut short, per thread, 30m"},
}
