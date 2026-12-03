### Fixed

- The quota tracker now fetches usage on filter and pagination changes, so newly visible Kiro accounts show their credit limits without waiting for an auto-refresh. This follows the dashboard flow in upstream `decolua/9router` commit `5f925cf`. Verified with a Chromium regression test and a live AWS Builder ID quota read.
