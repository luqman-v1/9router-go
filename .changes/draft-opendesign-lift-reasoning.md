### proxy

- OpenDesign chat lane now lifts vendor reasoning aliases (`reasoning` / `reasoning_details[]`) into `reasoning_content` for OpenAI-shaped clients (upstream decolua/9router#9fe7ccb0). The lane writes the upstream body itself, so the generic passthrough's lift never ran; the lift is applied at the lane's SSE writer, chat lane only.
- Fixed a latent bug in the shared SSE payload patch reader: when the final read carried its bytes together with io.EOF, the tail was patched as one blob, so every payload in a multi-line tail passed through unpatched.
