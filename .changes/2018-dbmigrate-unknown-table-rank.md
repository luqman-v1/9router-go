### Fixed

- Assign tables absent from `importOrder` a rank after known tables in `migrationFiles` instead of zero, so unknown/legacy tables are imported alphabetically last rather than before parent tables like `providerConnections` and `accounts`.
