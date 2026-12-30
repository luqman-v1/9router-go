package executor

// The constants below are the Freebuff CLI's own strings, taken from the
// shipped release binary (freebuff 0.2.38). The CLI sends them verbatim on
// every request, so a proxy that sends different text does not look like the
// client it claims to be — which is what an anti-abuse check looks for.
//
// They live in their own file because they are long and they change only when
// the upstream CLI changes.

const freebuffEndTurnDescription = "" +
	"Only use this tool to hand control back to the user.\n" +
	"\n" +
	"- When to use: after you have completed a meaningful chunk of work and you are either (a) fully done, or (b) explicitly waiting for the user's next message.\n" +
	"- Do NOT use: as a stop token mid-work, to pause between tool calls, to wait for tool results, or to \"check in\" unnecessarily.\n" +
	"- Before calling: finish all pending steps, resolve tool results, and include any outputs the user needs to review.\n" +
	"- Effect: Signals the UI to wait for the user's reply; any pending tool results will be ignored.\n" +
	"\n" +
	"*INCORRECT USAGE*:\n" +
	"<some_tool_that_produces_results_params_example> null </some_tool_that_produces_results_params_example>\n" +
	"\n" +
	"<end_turn_params_example> {} </end_turn_params_example>\n" +
	"\n" +
	"*CORRECT USAGE*:\n" +
	"All done! Would you like some more help with xyz?\n" +
	"\n" +
	"<end_turn_params_example> {} </end_turn_params_example>"
