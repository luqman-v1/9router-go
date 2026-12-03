### Documentation moved out of this repository

- The wiki pages, the site generator that rendered them, the static assets they
  needed, and the `pages.yml` deploy workflow all moved to
  [`9router-go/wiki`](https://github.com/9router-go/wiki), which publishes
  [9router-go.github.io/wiki](https://9router-go.github.io/wiki/). That
  repository keeps a sync workflow that pulls these paths from `main` daily, so
  the documentation stays current without living here.
- `README.md` and the dashboard's Telegram link now point at the new site. The
  Telegram redirect itself is unchanged in behaviour — only its host moved,
  because the file that holds the invite lives in the wiki repository now.
- `make wiki-build` and `make wiki-serve` are gone; the site is generated where
  it is published. No runtime, gateway or dashboard code was touched.