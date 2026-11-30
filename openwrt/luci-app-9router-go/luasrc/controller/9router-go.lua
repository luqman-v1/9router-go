-- LuCI controller for 9router-go.
--
-- Written for the Lua LuCI that `luci-compat` provides on 21.02 and later, the
-- oldest release the package supports.
--
-- Lifecycle actions go through /etc/init.d/9router-go rather than the gateway's
-- HTTP API so they still work when the gateway is wedged: the init script talks
-- to procd, which does not depend on the process it is asked about.

module("luci.controller.9router-go", package.seeall)

function index()
	-- No nixio, and no local helper either: on a minimal image `require
	-- "nixio.fs"` returns nil and takes the whole LuCI menu down with
	-- `attempt to index upvalue 'fs'`, on every page, not just this app's -
	-- and LuCI's controller loader resolves a module-level local function as
	-- nil at call time (`attempt to call upvalue 'config_present'`). The probe
	-- is a plain io.open, inlined, at the point of use.
	local cfg = io.open("/etc/config/9router-go", "r")
	if not cfg then
		return
	end
	cfg:close()

	local page
	page = entry({"admin", "services", "9router-go"}, cbi("9router-go/main"), _("9router-go"), 60)
	page.dependent = false
	page.acl_depends = { "luci-app-9router-go" }

	-- Leaf endpoint the page's buttons post to. Kept separate from the page so
	-- the form's own Apply behaviour is untouched.
	page = entry({"admin", "services", "9router-go", "action"}, call("service_action"))
	page.leaf = true
	page.acl_depends = { "luci-app-9router-go" }
end

-- Every action name is checked against a fixed table before it reaches the
-- shell, so nothing from the request is interpolated into a command.
local ACTIONS = { start = true, stop = true, restart = true }

local function read_state()
	local pid = nil
	-- io.open, not nixio.fs: the module is absent on a minimal image and the
	-- page's own buttons would answer 500 with `attempt to index global 'fs'`.
	local pidtxt
	local f = io.open("/var/run/9router-go.pid", "r")
	if f then
		pidtxt = f:read("*a")
		f:close()
	end
	if pidtxt and #pidtxt > 0 then
		pid = pidtxt:match("^%s*(%d+)")
	end

	local running = false
	if pid and pid ~= "" then
		local ok = os.execute("kill -0 " .. pid .. " 2>/dev/null")
		running = (ok == 0 or ok == true)
		-- A pid file left behind by a process that is gone makes the page
		-- claim "running" forever. Clear it the moment it is proven stale.
		if not running then
			os.remove("/var/run/9router-go.pid")
			pid = nil
		end
	end
	return running, pid
end

function service_action()
	local action = luci.http.formvalue("action")

	if not ACTIONS[action] then
		luci.http.status(400, "bad action")
		luci.http.prepare_content("application/json")
		luci.http.write('{"ok":false,"error":"bad action"}')
		return
	end

	os.execute("/etc/init.d/9router-go " .. action .. " >/dev/null 2>&1")

	-- The init script returns before procd has finished spawning or killing,
	-- so a state read immediately afterwards is the *previous* one: Stop
	-- answered "running" and Start answered "stopped", which made the page's
	-- buttons look like they did nothing. Wait for the state the action asked
	-- for, up to five seconds, then report that.
	local want = (action ~= "stop")
	local running, pid = read_state()
	local tries = 0
	while running ~= want and tries < 5 do
		tries = tries + 1
		os.execute("sleep 1")
		running, pid = read_state()
	end

	local body
	if pid then
		body = string.format('{"ok":true,"action":"%s","running":%s,"pid":"%s"}',
			action, tostring(running), pid)
	else
		body = string.format('{"ok":true,"action":"%s","running":%s,"pid":null}',
			action, tostring(running))
	end

	luci.http.prepare_content("application/json")
	luci.http.write(body)
end
