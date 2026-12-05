package tools

// Rightsizing is the k8s_recommend_resources result. Key order is the TypeScript return
// literal's: IdleWorkloads is LAST on purpose, so the agent's head-and-tail compaction never
// drops it, and recommendationRows() reads the array after the "recommendations" key.
type Rightsizing struct {
	Scanned                 Scanned          `json:"scanned"`
	PotentialRequestSavings PotentialSavings `json:"potentialRequestSavings"`
	RecommendationsTotal    int              `json:"recommendationsTotal"`
	Recommendations         []Recommendation `json:"recommendations"`
	IdleWorkloads           []IdleWorkload   `json:"idleWorkloads"`
}

// Scanned counts containers looked at and those with metrics.
type Scanned struct {
	Containers  int `json:"containers"`
	WithMetrics int `json:"withMetrics"`
}

// PotentialSavings is the summed request saving, already formatted (e.g. "2775m", "2676Mi").
type PotentialSavings struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}

// Current is the container's resources now; null when unset.
type Current struct {
	CPURequest    *string `json:"cpuRequest"`
	MemoryRequest *string `json:"memoryRequest"`
	CPULimit      *string `json:"cpuLimit"`
	MemoryLimit   *string `json:"memoryLimit"`
}

// Observed is what was measured. A container with no samples carries only Note (and
// MemoryNote); one with samples carries the rest. CPUThrottlePct is a pointer: 0 is a value.
type Observed struct {
	Note           string   `json:"note,omitempty"`
	CPUP95         string   `json:"cpuP95,omitempty"`
	MemoryPeak     string   `json:"memoryPeak,omitempty"`
	CPUThrottlePct *float64 `json:"cpuThrottlePct,omitempty"`
	MemoryNote     string   `json:"memoryNote,omitempty"`
}

// Recommended is the suggested sizing; an OOM-killed container without samples has MemoryLimit only.
type Recommended struct {
	CPURequest    string `json:"cpuRequest,omitempty"`
	MemoryRequest string `json:"memoryRequest,omitempty"`
	MemoryLimit   string `json:"memoryLimit,omitempty"`
	CPULimit      string `json:"cpuLimit,omitempty"`
}

// Savings is the request freed by following the recommendation.
type Savings struct {
	CPUCores    float64 `json:"cpuCores"`
	MemoryBytes float64 `json:"memoryBytes"`
}

// Recommendation is one container's verdict. Flags includes FlagOOMKilled when it applies.
type Recommendation struct {
	Kind        string       `json:"kind"`
	Namespace   string       `json:"namespace"`
	Workload    string       `json:"workload"`
	Container   string       `json:"container"`
	Replicas    int          `json:"replicas"`
	Flags       []string     `json:"flags"`
	Current     Current      `json:"current"`
	Observed    Observed     `json:"observed"`
	Recommended *Recommended `json:"recommended,omitempty"`
	Savings     *Savings     `json:"savings,omitempty"`
}

// IdleWorkload is a workload every measured container of which was idle. Key is the exact
// `namespace/Kind/workload` substring the agent's quarantine gate tests for.
type IdleWorkload struct {
	Key         string `json:"key"`
	Kind        string `json:"kind"`
	Namespace   string `json:"namespace"`
	Workload    string `json:"workload"`
	Replicas    int    `json:"replicas"`
	CPUP95Below string `json:"cpuP95Below"`
}
