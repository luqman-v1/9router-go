### fix(chat): merge antigravity project id under the connection refresh lock

- Run `storeAntigravityProjectID`'s Get→merge→`ReplaceProviderConnectionPayload` of the whole `Data` blob inside `oauth.WithRefreshLock(connectionID, …)` and re-read the row inside the lock, so the project-id write serialises with the OAuth refresh writers instead of clobbering a refresh that landed between its read and its write (the account then ran on a rotated-away token until the next refresh).
- Add the `storeProjectIDAfterGet` test seam (nil in production) and `TestStoreAntigravityProjectIDSerialisesWithRefresh`, which parks a refresh writer mid-write and proves the final blob keeps both the project id and the rotated token (RED on the pre-fix tree, GREEN here).
