### Fixed

- Capabilities: a table row that declares `tools:false` now publishes that verdict. `mergeCapabilities` OR-ed the flag with `DefaultCapabilities.Tools`, so `gpt-image-1` (declared `tools:false`) resolved as tool-capable and consumers could send function declarations to an image endpoint. A tri-state `ToolsDeclared` carries an explicit verdict; an omitted flag still inherits the default.
