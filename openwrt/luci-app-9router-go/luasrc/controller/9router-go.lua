-- LuCI controller for 9router-go.
--
-- Written for the Lua LuCI that OpenWrt 18.06 and 19.07 run natively (also
-- available as `luci-compat` on 21.02+). This is the tree that works on the
-- oldest release the package supports, so it is the tree the package ships.
--
-- Lifecycle actions go through /etc/init.d/9router-go rather than the gateway's
-- HTTP API so they still work when the gateway is wedged: the init script talks
-- to procd, which does not depend on the process it is asked about.

module("luci.controller.9router-go", package.seeall)

function index()
	-- No nixio: on a minimal image `require "nixio.fs"` returns nil, and the
	-- module-level local it was stored in then fails as `attempt to index
	-- upvalue 'fs'` - which takes the whole LuCI menu down, on every page, not
	-- just this app's. A plain io.open, inlined at the point of use, has no
	-- such dependency.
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
	-- Dashboard credential actions. Both reach the gateway's own API from the
	-- router itself: the reset route is loopback-only by design, and the change
	-- route needs the current password, which the operator types here rather
	-- than in a dashboard session that may be exactly what is locked out.
	page = entry({"admin", "services", "9router-go", "password"}, call("password_action"))
	page.leaf = true
	page.acl_depends = { "luci-app-9router-go" }
end

-- Every action name is checked against a fixed table before it reaches the
-- shell, so nothing from the request is interpolated into a command.
local ACTIONS = { start = true, stop = true, restart = true }

local function read_state()
	local pid = nil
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

-- Reads the gateway's listen port from UCI, so the credential actions talk to
-- the instance the operator configured rather than a hard-coded one.
local function gateway_url(path)
	local port = luci.util.trim(luci.sys.exec("uci -q get 9router-go.main.port") or "")
	if port == "" then
		port = "20130"
	end
	return "http://127.0.0.1:" .. port .. path
end

-- The gateway's CLI token, the same value internal/auth/clitoken.go derives
-- from the two secrets under data_dir. Asking the binary for it is deliberate:
-- re-deriving it in Lua would be a second implementation that can drift, and
-- reading the secret files directly races the very first start, when they do
-- not exist yet.
local function cli_token()
	local token = luci.util.trim(luci.sys.exec("/usr/bin/9router-go token 2>/dev/null") or "")
	if token == "" then
		return nil
	end
	return token
end

-- Calls the gateway from the router itself and returns its HTTP status and
-- response text. curl, not wget: busybox wget cannot send a PATCH and cannot
-- report the status code, and both are needed to tell "wrong password" (401)
-- from "gateway down" (no answer at all).
local function gateway_request(method, path, body)
	local escaped = body:gsub("'", "'\\''")
	local token = cli_token()
	local auth = ""
	if token and token ~= "" then
		auth = " -H 'x-9r-cli-token: " .. token .. "'"
	end
	local cmd = "curl -sS -m 10 -w '\\n%{http_code}' -X " .. method
		.. " -H 'Content-Type: application/json'" .. auth .. " --data-binary '"
		.. escaped .. "' " .. gateway_url(path) .. " 2>/dev/null"
	local r = io.popen(cmd, "r")
	if not r then
		return nil, ""
	end
	local out = r:read("*a") or ""
	r:close()
	-- The status is the last line; the body before it is JSON and may itself
	-- contain newlines, so the split is anchored at the end rather than at the
	-- first newline. A body that ends with one leaves an empty line between the
	-- two, which the second pattern absorbs.
	local text, code = out:match("^(.-)\n(%d%d%d)%s*$")
	if not code then
		text, code = out:match("^(.-)\n+\n(%d%d%d)%s*$")
	end
	return tonumber(code), text or out
end

local function json_escape(v)
	return (tostring(v):gsub('[%c"\\]', function(c)
		local map = { ['"'] = '\\"', ['\\'] = '\\\\', ['\n'] = '\\n', ['\r'] = '\\r', ['\t'] = '\\t' }
		return map[c] or string.format("\\u%04x", c:byte())
	end))
end

local function reply_json(ok, message)
	luci.http.prepare_content("application/json")
	luci.http.write('{"ok":' .. (ok and "true" or "false")
		.. ',"message":"' .. json_escape(message) .. '"}')
end

-- Clears the stored dashboard password so the gateway falls back to the
-- configured initial password, or changes it with the current one supplied.
-- The gateway's reset route is loopback-only and demands {"confirm":true};
-- this is that same call, made from the router, so an operator who is locked
-- out recovers without SSH.
function password_action()
	local action = luci.http.formvalue("action")
	if action == "reset" then
		local code = gateway_request("POST", "/api/auth/reset-password", '{"confirm":true}')
		if code == 200 then
			reply_json(true, "Stored password cleared. The dashboard now accepts the initial password.")
		elseif code == 429 then
			reply_json(false, "Too many reset attempts. Wait a minute and try again.")
		else
			reply_json(false, "The gateway refused the reset (" .. tostring(code) .. ")")
		end
		return
	end
	if action == "change" then
		local current = luci.http.formvalue("current") or ""
		local new = luci.http.formvalue("new") or ""
		local again = luci.http.formvalue("again") or ""
		if #new < 8 then
			reply_json(false, "The new password must be at least 8 characters.")
			return
		end
		if new ~= again then
			reply_json(false, "The two new passwords do not match.")
			return
		end
		local body = '{"currentPassword":"' .. json_escape(current)
			.. '","newPassword":"' .. json_escape(new) .. '"}'
		local code = gateway_request("PATCH", "/api/settings", body)
		if code == 200 then
			reply_json(true, "Dashboard password changed.")
		elseif code == 401 or code == 403 then
			reply_json(false, "The current password is wrong.")
		else
			reply_json(false, "The gateway refused the change (" .. tostring(code) .. ")")
		end
		return
	end
	luci.http.status(400, "bad action")
	reply_json(false, "bad action")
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
