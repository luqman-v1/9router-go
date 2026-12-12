### fix(tokensaver): preserve the freshest tool result during compaction

- The protected-turn cutoff ignored tool results, so the tool output feeding the protected assistant answer could be compacted away while the answer stayed intact.
- The cutoff now covers a contiguous tool-result run when the preceding assistant turn requested those tools.
- Older tool results still compact; plain conversations and the existing multibyte regression are unchanged.
- Verified with a table-free regression test over a two-turn tool-call conversation plus unit coverage for the cutoff rule.