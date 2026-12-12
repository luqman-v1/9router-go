### Fixed
- Dashboard "Edit model" dialog: the Model ID is now editable. A rename saves the row under the new key, deletes the old one and prunes it from the disabled list; a duplicate id is refused. e2e `web/e2e/customModelRename.test.ts` covers it (#2262).
