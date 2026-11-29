### Surface provider error events on the Claude translation lane

A refused MiniMax tool call arrives as an in-band `event: error` frame on the
Claude Messages wire (or a Claude-shaped error envelope under HTTP 200 when the
client did not ask for a stream). The Claude-to-OpenAI translation had no frame
for either: the error was dropped, the streaming client got a truncated turn
with a fabricated `network_error` finish_reason, and the non-streaming client
got a featureless 502 that named neither the provider's status nor its reason.
An agent shown no reason re-issues the same tool call, which is the loop issue
#1505 reports.

The translation lane now swallows the error frame and reports it exactly like
the passthrough lane already did: an OpenAI in-band error frame carrying the
provider's own message, plus the upstream failure the fallback layer classifies.
The non-streaming envelope is read before translation for the same reason. New
`proxy.InbandErrorFailure` is the shared detection both paths use. Two
refinements from review: a stream that recovers past the error and still
delivers a terminal frame serves its answer (the completed-turn rule the
passthrough already follows), and a 200 envelope reports the status it carries
(`status`), never an application `code`, so the failure keeps its fallback
eligibility.