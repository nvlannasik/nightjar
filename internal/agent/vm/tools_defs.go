package vm

import (
	"encoding/json"

	"github.com/nvlannasik/nightjar/pkg/llm"
)

// The five virtual tools as the model sees them (TS tools.ts DEFINITION constants), name,
// description and schema byte for byte: they sit in the tool list and the prompt cache.
const (
	RestartTool  = "vm_restart_service"
	SnapshotTool = "node_host_snapshot"
	HistoryTool  = "node_host_history"
	JournalTool  = "node_journal"
	BalanceTool  = "control_plane_balance"
)

var restartDef = llm.ToolDefinition{
	Name:        "vm_restart_service",
	Description: "[WRITE] Restart one systemd unit on a registered VM (not Kubernetes). The VM's own agent pulls the approved action and runs `systemctl restart <unit>` only if the unit is in its local allowlist. dry_run=true checks the VM is alive and allows the unit.",
	InputSchema: json.RawMessage("{\"type\":\"object\",\"required\":[\"host\",\"unit\"],\"properties\":{\"host\":{\"type\":\"string\"},\"unit\":{\"type\":\"string\"},\"dry_run\":{\"type\":\"boolean\"},\"remediation_id\":{\"type\":\"number\"}}}"),
}

var snapshotDef = llm.ToolDefinition{
	Name:        "node_host_snapshot",
	Description: "Host-level view of ONE node (or registered VM) from its devops-vm-agent, refreshed every minute: memory (total/available/anon/cache, swap), the largest processes by RSS each with its systemd unit or `kubepods`, memory per systemd service (etcd, kubelet, containerd), all pods' memory together, root disk, load. The ONLY tool that sees what runs OUTSIDE Kubernetes pods — call it when k8s_node_pods shows the node's usage well above its pods' total working set, and on control-plane nodes, where etcd runs as a systemd service and is no pod. Process names only, never command lines. Also answers for a standalone VM (no cluster). `cluster` defaults to the cluster this investigation is bound to; pass it when a node name exists in two clusters.",
	InputSchema: json.RawMessage("{\"type\":\"object\",\"required\":[\"node\"],\"properties\":{\"node\":{\"type\":\"string\",\"description\":\"Node name, e.g. master3-vm, or a standalone VM's name\"},\"cluster\":{\"type\":\"string\",\"description\":\"The node's cluster, e.g. dev. Omit for a standalone VM or to use this investigation's cluster.\"}}}"),
}

var historyDef = llm.ToolDefinition{
	Name:        "node_host_history",
	Description: "History of ONE node's (or registered VM's) host view from its devops-vm-agent: a point every 5 minutes, kept 7 days. Returns, computed for you: memory used/available/anonymous/all pods/systemd services at the window's start and end with min/max, the systemd services and processes whose memory MOVED by 10Mi or more (start, end, peak, change, percent — largest first), the lowest available memory and when, 12 evenly spaced samples, root disk usage with days-to-full when it is filling, and gaps where the host stopped reporting. Call it after node_host_snapshot to answer what GREW (a leak, etcd growing, a service creeping up) or since when a node has been short — one snapshot cannot say. `cluster` as in node_host_snapshot.",
	InputSchema: json.RawMessage("{\"type\":\"object\",\"required\":[\"node\"],\"properties\":{\"node\":{\"type\":\"string\",\"description\":\"Node name, e.g. master3-vm, or a standalone VM's name\"},\"cluster\":{\"type\":\"string\",\"description\":\"The node's cluster, e.g. dev. Omit for a standalone VM or to use this investigation's cluster.\"},\"hours\":{\"type\":\"number\",\"description\":\"How far back, in hours (default 24, max 168)\"}}}"),
}

var balanceDef = llm.ToolDefinition{
	Name:        "control_plane_balance",
	Description: "How load is spread across the control-plane nodes: which master holds each leader role (controller-manager, scheduler, the API VIP — kube-vip, which receives every request from outside the cluster), each API server's long-running requests (watches) and resident memory, and each master's available memory from its host agent — with the findings already computed: roles concentrated on one master, watches that do not spread, and whether the busiest master is the one with the least memory. Call it for MemoryPressure or slowness on a control-plane node. Read-only; it proposes nothing — leader roles move only when a control-plane component restarts, which is never a fix to propose.",
	InputSchema: json.RawMessage("{\"type\":\"object\",\"properties\":{}}"),
}

var journalDef = llm.ToolDefinition{
	Name:        "node_journal",
	Description: "The last lines of ONE systemd unit's journal on a node (or registered VM), read by its devops-vm-agent — kubelet, containerd, etcd and the host's restart allowlist, nothing else; secret-looking values are redacted on the host. The ONLY way to read logs of what runs OUTSIDE pods: why the kubelet evicted or went NotReady, containerd image pull or sandbox errors, etcd slow-request or leader-election messages. Takes up to ~40 s (the host pulls it). `cluster` as in node_host_snapshot.",
	InputSchema: json.RawMessage("{\"type\":\"object\",\"required\":[\"node\",\"unit\"],\"properties\":{\"node\":{\"type\":\"string\",\"description\":\"Node name, e.g. master3-vm, or a standalone VM's name\"},\"unit\":{\"type\":\"string\",\"description\":\"systemd unit, e.g. kubelet.service, containerd.service, etcd.service\"},\"lines\":{\"type\":\"number\",\"description\":\"How many of the newest lines (default 100, max 500)\"},\"minutes\":{\"type\":\"number\",\"description\":\"Only lines from the last N minutes (optional, max 1440)\"},\"cluster\":{\"type\":\"string\",\"description\":\"The node's cluster. Omit for a standalone VM or to use this investigation's cluster.\"}}}"),
}

// toolDefinitions is the order getTools() appends them in.
func toolDefinitions() []llm.ToolDefinition {
	return []llm.ToolDefinition{restartDef, snapshotDef, historyDef, balanceDef, journalDef}
}
