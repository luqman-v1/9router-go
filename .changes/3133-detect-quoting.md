### fix(detection): escape quotes in loop finding messages

- The `consecutive_tool` and `repeated_error` findings format their names with `%q` instead of `\"%s\"`, so embedded quotes in a tool name or upstream error no longer break out of the quoted span. Clears CodeQL `go/unsafe-quoting` alerts #157/#158.
