package executor

// grokGoldenClassificationFixture was recorded from pristine main (0b9c20a7f)
// before the regexp hoisting in issue #2823; it must not change.
const grokGoldenClassificationFixture = `intent=bash pick="bash"
intent=readFile pick="read_file"
intent=webSearch pick="fetch_page"
intent=browsePage pick="fetch_page"
score intent=bash tool=bash = 185
score intent=bash tool=run_command = 165
score intent=bash tool=read_file = -130
score intent=bash tool=write_file = -80
score intent=bash tool=web_search = -130
score intent=bash tool=fetch_page = -80
score intent=bash tool=memory_store = -130
score intent=bash tool=grep_files = -130
score intent=bash tool=delegate_task = -80
score intent=bash tool=plain = -80
score intent=readFile tool=bash = -110
score intent=readFile tool=run_command = -110
score intent=readFile tool=read_file = 175
score intent=readFile tool=write_file = -60
score intent=readFile tool=web_search = -60
score intent=readFile tool=fetch_page = -60
score intent=readFile tool=memory_store = -60
score intent=readFile tool=grep_files = -60
score intent=readFile tool=delegate_task = -60
score intent=readFile tool=plain = -60
score intent=webSearch tool=bash = -170
score intent=webSearch tool=run_command = -170
score intent=webSearch tool=read_file = -170
score intent=webSearch tool=write_file = -170
score intent=webSearch tool=web_search = 35
score intent=webSearch tool=fetch_page = 250
score intent=webSearch tool=memory_store = -300
score intent=webSearch tool=grep_files = -120
score intent=webSearch tool=delegate_task = -120
score intent=webSearch tool=plain = -120
score intent=browsePage tool=bash = -110
score intent=browsePage tool=run_command = -110
score intent=browsePage tool=read_file = -110
score intent=browsePage tool=write_file = -110
score intent=browsePage tool=web_search = 35
score intent=browsePage tool=fetch_page = 310
score intent=browsePage tool=memory_store = -240
score intent=browsePage tool=grep_files = -60
score intent=browsePage tool=delegate_task = -60
score intent=browsePage tool=plain = -60
classify bash: terminal=true fileRead=false urlFetch=false webSearch=false ctxMem=false meta=false order=70
classify run_command: terminal=true fileRead=false urlFetch=false webSearch=false ctxMem=false meta=false order=70
classify read_file: terminal=false fileRead=true urlFetch=false webSearch=false ctxMem=false meta=false order=75
classify write_file: terminal=false fileRead=false urlFetch=false webSearch=false ctxMem=false meta=false order=50
classify web_search: terminal=false fileRead=false urlFetch=false webSearch=true ctxMem=false meta=false order=85
classify fetch_page: terminal=false fileRead=false urlFetch=true webSearch=false ctxMem=false meta=false order=90
classify memory_store: terminal=false fileRead=false urlFetch=false webSearch=false ctxMem=true meta=true order=20
classify grep_files: terminal=false fileRead=false urlFetch=false webSearch=false ctxMem=false meta=false order=60
classify delegate_task: terminal=false fileRead=false urlFetch=false webSearch=false ctxMem=false meta=false order=40
classify plain: terminal=false fileRead=false urlFetch=false webSearch=false ctxMem=false meta=false order=30
normalize "run  THE   command" = "run the command"
normalize "  spaced\tout\nname " = " spaced out name "
normalize "fetch https://x.dev page" = "fetch https://x.dev page"
wantsURL "https://a.dev" = true
wantsURL "http://a.dev" = true
wantsURL "see https page" = false
wantsURL "no url here" = false
wantsURL "xhttps://weird" = true
`
