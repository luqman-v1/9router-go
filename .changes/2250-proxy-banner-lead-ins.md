### fix(proxy): hold split fault banners at every recognizable opening

- Added the missing `bannerLeadIns` openings for patterns a split stream can reach as its first fragment.
- Added regression tests for the opening list and a split `Request refused` banner.
- Verified with the proxy suite apart from the host-specific OpenCode project-id case, reproduced on pristine base.