### Fixed

- Check `HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run` in `windows-run` status checks so Task Manager disabled entries report `Enabled: false`, and clear any stale override on install and uninstall.
