### 🐛 Qoder CN / Qoder Teams OAuth button starts the device login

- The Connect (OAuth) button on the `qoder-cn` and `qoder-team` provider pages
  fell through to the manual-token modal instead of the device-code flow:
  `isDeviceOAuth` in `ProviderDetailView.svelte` listed only `qoder`, while the
  backend device endpoint (`internal/handlers/oauth/device.go`) has served the
  whole Qoder family the whole time.
- Both ids are added to the shared gate, so the button calls
  `POST /api/oauth/device/start` again — `qoder-cn` is fixed on `main`, and
  `qoder-team` is covered the day #1595 merges.
- Pinned by `web/e2e/qoderDeviceOAuth.test.ts`: it fails on `origin/main`
  (the device-start request is never sent) and passes on the fix; the
  endpoints are intercepted in the browser so the suite stays offline.