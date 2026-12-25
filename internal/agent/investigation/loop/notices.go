package loop

import "strings"

// Every text the loop injects, verbatim from the TS agent (agent/loop/control.ts, log-gap.ts). They
// are prompt content: the model reads them, and a reworded one is a replay divergence. The test
// pins each against the TS value.

// ToolBudgetNotice: conversation mode's tool budget is spent. Answer, and stay out of RCA format.
const ToolBudgetNotice = "[TOOL BUDGET REACHED — compose your final answer now from the data above. Tool calls are disabled. " +
	"Reply in plain Slack mrkdwn — do NOT use the RCA incident format. If something looked anomalous, " +
	"mention it in one line and offer to investigate.]"

// finalTurnInstruction is shared by the two hard ceilings: their reader is the alert path, whose
// answer IS the RCA, so the instruction is identical and written once. Neither says anything about
// output format: the system prompt and the response-mode marker keep deciding the shape.
const finalTurnInstruction = "this is your final turn and tool calls are disabled. Write the answer now " +
	"from the evidence already gathered. Do not ask for more data and do not promise follow-up work. " +
	"Thin evidence is not a reason to withhold a conclusion: give your best root-cause hypothesis, and if " +
	"you are producing an RCA set Confidence to Low and name the one check that would confirm it."

// IterationCeilingNotice: ten LLM calls spent.
const IterationCeilingNotice = "[ITERATION LIMIT REACHED — " + finalTurnInstruction + "]"

// TimeBudgetNotice: the wall-clock ceiling. A model out of TIME has no cheaper question available.
const TimeBudgetNotice = "[TIME BUDGET REACHED — " + finalTurnInstruction + "]"

// NoEvidenceNotice: an alert answered without reading anything.
const NoEvidenceNotice = "[EVIDENCE GAP — you answered an alert without calling a single tool. Everything above is the " +
	"alert payload and what you already believed; none of it was read from the cluster. An alert " +
	"names a symptom and a subject, and it is the starting point of an investigation rather than its " +
	"evidence. Go and look: the pod's state and events, the workload's spec, the logs of whatever is " +
	"failing. If what you find contradicts the answer you just wrote, the answer was wrong and the " +
	"evidence wins. Say what you actually read.]"

// AlertInScopeNotice: an alert answered with the out-of-scope line.
const AlertInScopeNotice = "[THIS IS AN ALERT, NOT A QUESTION — Alertmanager fired it about a workload in this cluster, so " +
	"it is in scope by definition, and the out-of-scope line is never an answer to one. Nobody asked " +
	"you anything else. Carry on with the investigation: call the tools if you still need evidence, " +
	"then write the RCA from what this thread already holds. A query that came back empty, or a " +
	"repeated call that returned the result you already had, is a finding to state — not a reason to " +
	"stop.]"

// FabricatedEvidenceNotice: a tool-free answer that presents tool output it never fetched.
const FabricatedEvidenceNotice = "[FABRICATED EVIDENCE — the answer you just wrote quotes log lines or cluster output, and you " +
	"have not called a single tool this run. Nothing in it was read from the cluster; you wrote what " +
	"such output usually looks like. Delete it. Call the tools for what you were asked about, and " +
	"answer only from what comes back — quoting a timestamp, a pod name or a JSON field you did not " +
	"receive is the one thing that makes every other answer unusable. If the request is ambiguous " +
	"(a name matching many workloads), ask which one instead of picking one and inventing its logs.]"

// DelegateBudgetNotice is a delegate's ceiling, for both of them: its reader is the lead
// investigation, never a human, so there is no budget-vs-iteration distinction to draw.
const DelegateBudgetNotice = "[BUDGET REACHED — this is your final turn and tool calls are disabled. Report now to the lead " +
	"investigation that asked for this, NOT to a human in Slack: open with SUPPORTED, CONTRADICTED " +
	"or UNPROVEN, then the evidence behind that verdict, each claim naming the tool it came from. " +
	"Do not use the RCA incident format, do not address a reader, and do not offer to investigate " +
	"further — there is no one to offer it to. Running out of budget is not a reason to withhold a " +
	"verdict: answer UNPROVEN and name what you could not check.]"

// RepeatNotice prefixes a memoised result. Loud on purpose: the model has to be told the result is a
// property of the data, not of how it asked.
const RepeatNotice = "[repeat call] You already ran this exact tool with these exact arguments in this " +
	"investigation. The result below is that same result — calling it again, or with the " +
	"arguments spelled differently, returns this. If it is empty, the data does not exist: " +
	"query something else or answer with what you have.\n\n"

// LogGapNotice: an alert whose playbook reads container logs answered with no log line read.
const LogGapNotice = "[EVIDENCE GAP — the playbook for this alert reads the container's own logs, and no log query has " +
	"returned any lines yet. Before you answer, call `k8s_get_pod_logs` (tail_lines: 200) on an affected " +
	"pod. Pick the instance from the pod's state, not from habit: if the container has RESTARTED or is " +
	"in CrashLoopBackOff, the crash message is in the dead instance, so pass `previous: true`; if the " +
	"pod is Running and has not restarted, there IS no previous instance — fetch the current logs. If a " +
	"`previous: true` call comes back empty or not-found, that is the answer to which instance to read, " +
	"so retry without it rather than reporting the logs as unavailable. If a log query came back empty, " +
	"that is a fact about the QUERY and not about the workload: drop the level/severity filter and widen " +
	"the selector, or read the pod logs directly instead of Loki. Only if the logs are genuinely " +
	"unavailable after that, say so explicitly in the answer and state what it leaves unconfirmed — and " +
	"lower the Confidence only if your conclusion actually depends on them. Finding a healthy workload " +
	"and quiet logs is a complete answer, not a thin one. Do not recommend that a human run a log query " +
	"you can run yourself. This notice is not a request to show logs: once you have read them, answer " +
	"with your complete answer again, in the same format, with the log lines as its evidence.]"

// EvidenceStampPrefix opens the stamp appended to a tool round's results.
const EvidenceStampPrefix = "[EVIDENCE READ AT]"

// noticeHeads are the first words of the notices the gates append as user messages. The page about a thread
// shows such a message as the harness's, not the person's, so a new gate notice needs its head here; the test
// in isnotice_test.go lists every call site.
var noticeHeads = []string{
	"[EVIDENCE GAP", "[THIS IS AN ALERT, NOT A QUESTION", "[FABRICATED EVIDENCE",
	"[INCOMPLETE RCA", "[UNGROUNDED NAMES", "[UNSAFE ADVICE",
	"[TOOL BUDGET REACHED", "[ITERATION LIMIT REACHED", "[TIME BUDGET REACHED",
}

// IsNotice reports whether text, a user message stored in a thread, is a notice a gate wrote. A person's turn
// starts with the time context, so it never starts with one of these.
func IsNotice(text string) bool {
	for _, h := range noticeHeads {
		if strings.HasPrefix(text, h) {
			return true
		}
	}
	return false
}
