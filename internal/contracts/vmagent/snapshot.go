package vmagent

// Snapshot is what a host is doing, sent with every heartbeat (names only, never command lines).
// Every section is best-effort: a missing /proc file leaves that section out.
type Snapshot struct {
	Memory              *Memory   `json:"memory,omitempty"`
	Load                []float64 `json:"load,omitempty"`
	UptimeSeconds       *int64    `json:"uptimeSeconds,omitempty"`
	Processes           []Process `json:"processes,omitempty"`
	ProcessCount        *int      `json:"processCount,omitempty"`
	Units               []UnitMem `json:"units,omitempty"`
	KubepodsMemoryBytes *int64    `json:"kubepodsMemoryBytes,omitempty"`
	RootDisk            *Disk     `json:"rootDisk,omitempty"`
}

// Memory is host memory in bytes.
type Memory struct {
	TotalBytes     int64 `json:"totalBytes"`
	AvailableBytes int64 `json:"availableBytes"`
	AnonBytes      int64 `json:"anonBytes"`
	CachedBytes    int64 `json:"cachedBytes"`
	SwapTotalBytes int64 `json:"swapTotalBytes"`
	SwapFreeBytes  int64 `json:"swapFreeBytes"`
}

// Process is one of the top processes by RSS. Unit is the systemd unit, "kubepods" for a
// container, or null when the cgroup names none.
type Process struct {
	Name     string  `json:"name"`
	PID      int     `json:"pid"`
	RSSBytes int64   `json:"rssBytes"`
	Unit     *string `json:"unit"`
}

// UnitMem is the memory of one system.slice service (page cache included).
type UnitMem struct {
	Unit        string `json:"unit"`
	MemoryBytes int64  `json:"memoryBytes"`
}

// Disk is the root filesystem.
type Disk struct {
	TotalBytes     int64 `json:"totalBytes"`
	AvailableBytes int64 `json:"availableBytes"`
}
