package common

// ClaudeReplyAudit is what one Claude reply shows about whether and how much it
// may be billed. Settlement reads it.
type ClaudeReplyAudit struct {
	Refused bool
	// RefusalCategory is stop_details.category as the upstream sent it, "null"
	// for an explicit null, and empty when the upstream sent no category.
	RefusalCategory string
	// HasOutput is set once the model produced any text, thinking or tool block.
	HasOutput bool
	// HostedSteps counts hosted tool calls and compactions. After each of them
	// the upstream may call the model again on the whole context, and the
	// reported input adds those calls up.
	HostedSteps int
	// CompactionInput is the prompt of the model call that summarized the
	// conversation before the reply, cache included. The charged input holds it
	// on top of the reply's own prompt.
	CompactionInput int
}

// RefusedBeforeOutput reports a refusal that gave the client nothing. The
// reported output count cannot tell, since it may be non-zero for an empty reply.
func (a ClaudeReplyAudit) RefusedBeforeOutput() bool {
	return a.Refused && !a.HasOutput
}
