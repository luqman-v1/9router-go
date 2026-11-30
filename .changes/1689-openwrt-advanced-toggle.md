### Added
- **Advanced settings sit behind a toggle.** The page mixed four fields an
  install touches with six tuning knobs (data directory, self-update, health
  check threshold and timeout, memory limit, open file limit, log level) that an
  operator opens once. They now live in their own section, shown when
  `advanced` is on.
  - The toggle is a UCI option (`option advanced '0'`), not a client-side
    collapse: the state survives a reload and is the same in every browser. The
    init script never reads it - it is a page preference only, and the values
    apply whether it is on or off.
  - Each advanced field carries `depends("advanced", "1")`, so CBI removes the
    row from the form entirely when the toggle is off rather than leaving a
    hidden input that still submits.
### Verified
- Chromium against the running VM: with the toggle off the memory-limit field is
  absent from the DOM; turning it on shows it; saving and reloading keeps the
  toggle on and the field visible; turning it off and saving removes the field
  again and the reload agrees.
