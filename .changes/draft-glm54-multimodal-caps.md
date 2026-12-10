### capabilities

- glm-5.4 now declares image, video and document input on every lane that serves
  it (upstream decolua/9router#1c6051a9 parity). The zcode exact entry gains the
  flags and a new `*glm-5.4*` pattern row carries them (with the 1M window) to
  lanes without an exact entry, which previously fell to the 200k `*glm-5*`
  floor and had their modalities stripped.
