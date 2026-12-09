### Fixed

- Content blocks from Gemini `generateContent` inline parts now follow the
  order the parts arrived in: an inlineData attachment between two text
  parts stays between them (decoded text merges into the surrounding text
  run) instead of all attachments hoisting after the text. Builds on the
  inline-attachment decode merged in #2014, including its 1 MiB decoded-payload
  bound; refs #2005.
