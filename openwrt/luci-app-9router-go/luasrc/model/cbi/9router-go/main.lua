-- CBI form for the 9router-go UCI settings.
--
-- Same tree as the controller: Lua CBI through luci-compat on 21.02+. Fields
-- map one-to-one onto /etc/config/9router-go, which the procd init script
-- reads.
--
-- The status panel is a SimpleSection whose template is the htm file beside
-- this one: CBI renders it, the form's Apply still saves, and no second menu
-- entry is needed.

local m, s, o

m = Map("9router-go", translate("9router-go"),
	translate("AI API proxy gateway. Settings take effect after a restart."))

s = m:section(SimpleSection, translate("Status"))
s.template = "9router-go/overview"

s = m:section(NamedSection, "main", "config", translate("General"))
s.addremove = false

o = s:option(Flag, "enabled", translate("Enabled"),
	translate("Start the gateway when the router boots."))
o.default = "1"
o.rmempty = false

o = s:option(Value, "port", translate("Port"),
	translate("The dashboard is served from this port as well."))
o.datatype = "port"
o.placeholder = "20130"
o.rmempty = false

-- Listen interface: every interface in /etc/config/network, plus "all". The
-- value is a name, not an address, so a DHCP lease that changes keeps working:
-- the init script resolves the name when the service starts.
o = s:option(ListValue, "interface", translate("Listen interface"),
	translate("Interface the gateway listens on. The address is resolved when the service starts, so a DHCP lease that changes needs no edit here."))
o.default = "all"
o.rmempty = false
o:value("all", translate("All interfaces"))
local net = require "luci.model.network".init()
local _, iface
for _, iface in ipairs(net:get_networks() or {}) do
	local name = iface:name()
	if name and name ~= "" then
		o:value(name, name)
	end
end
-- Listen address: the addresses the chosen interface actually carries, read at
-- render time, plus "all" and loopback. A free-form entry stays available
-- because the list cannot know an address that is not configured yet.
o = s:option(ListValue, "host", translate("Listen address"),
	translate("Address to bind. 127.0.0.1 keeps the dashboard off the LAN and reachable only through a tunnel."))
o.default = "all"
o.rmempty = false
o:value("all", translate("All addresses"))
o:value("127.0.0.1", translate("Loopback only (127.0.0.1)"))
local seen = { all = true, ["127.0.0.1"] = true }
local function add_address(addr, label)
	if addr and addr ~= "" and not seen[addr] then
		seen[addr] = true
		o:value(addr, label and (addr .. " (" .. label .. ")") or addr)
	end
end
-- ipaddrs() hands back luci.ip.cidr objects in some releases and plain strings
-- in others, so both shapes are read here rather than assuming one.
for _, iface in ipairs(net:get_networks() or {}) do
	local name = iface:name()
	for _, addr in ipairs(iface:ipaddrs() or {}) do
		local a
		if type(addr) == "table" and type(addr.host) == "function" then
			a = addr:host()
		elseif type(addr) == "table" and type(addr.address) == "function" then
			a = addr:address()
		else
			a = tostring(addr):gsub("/.*$", "")
		end
		if a and a:match("^%d+%.%d+%.%d+%.%d+$") then
			add_address(a, name)
		end
	end
end
-- Addresses on interfaces LuCI does not model (a bridge member, a tunnel) are
-- still bindable, so they are read from the kernel as a fallback.
local f = io.popen("ip -4 -o addr show 2>/dev/null")
if f then
	for line in f:lines() do
		local dev, addr = line:match("^%d+:%s+(%S+)%s+inet%s+([%d%.]+)")
		if dev and addr then
			add_address(addr, dev)
		end
	end
	f:close()
end
local current = m:get("main", "host")
if current and current ~= "" and not seen[current] then
	o:value(current, current .. " (" .. translate("current") .. ")")
end

o = s:option(Value, "initial_password", translate("Dashboard password"),
	translate("Password for the first dashboard login. Without it a fresh install refuses remote logins until the password is changed on the router itself. Stored in plain text in /etc/config; change it from the dashboard and clear this field afterwards."))
o.datatype = "string"
o.password = true
o.placeholder = translate("change on first login")
o = s:option(Flag, "open_lan", translate("Open LAN firewall"),
	translate("Allow the dashboard to be reached from the LAN. Disable this to keep it accessible only from the router itself."))
o.default = "0"

-- Advanced settings live in their own section and start collapsed: the four
-- fields above are what an install touches, and the rest are tuning knobs that
-- an operator opens once. The toggle is a plain CBI Flag backed by a UCI option,
-- so the state survives a reload and is the same on every browser - a purely
-- client-side collapse would forget itself on the next page load.
s = m:section(NamedSection, "main", "config", translate("Advanced"))
s.addremove = false
o = s:option(Flag, "advanced", translate("Show advanced settings"),
	translate("Tuning knobs for memory, file descriptors, logging and the health check. The defaults suit a router; open this only if you are changing them."))
o.default = "0"
o.rmempty = false
o = s:option(Value, "data_dir", translate("Data directory"),
	translate("Writable storage for the database, downloaded cloudflared and the runtime binary."))
o.datatype = "string"
o.placeholder = "/opt/9router"
o.rmempty = false
o:depends("advanced", "1")
o = s:option(Flag, "auto_update", translate("Self-update"),
	translate("Let the gateway replace its own binary under the data directory. Leave off to update through opkg only."))
o:depends("advanced", "1")
o = s:option(Flag, "healthcheck", translate("Health check"),
	translate("Probe /health once a minute and restart the gateway after a run of failures."))
o.default = "1"
o.rmempty = false
o:depends("advanced", "1")
o = s:option(Value, "healthcheck_threshold", translate("Health check failures before restart"),
	translate("Consecutive failed probes before the gateway is restarted."))
o.datatype = "uinteger"
o.placeholder = "3"
o:depends({ healthcheck = "1", advanced = "1" })
o = s:option(Value, "healthcheck_timeout", translate("Health check timeout (seconds)"),
	translate("How long a single probe may take before it counts as a failure."))
o.datatype = "uinteger"
o.placeholder = "5"
o:depends({ healthcheck = "1", advanced = "1" })
o = s:option(Value, "mem_limit", translate("Memory limit (MiB)"),
	translate("Soft heap ceiling passed to the gateway as GOMEMLIMIT. The garbage collector works harder near it instead of letting the router's OOM killer choose a victim. 0 disables the limit; on a 128 MB device try 64."))
o.datatype = "uinteger"
o.placeholder = "0"
o:depends("advanced", "1")
o = s:option(Value, "nofile_limit", translate("Open file limit"),
	translate("File descriptors the gateway may hold. Each proxied stream needs one for the client and one for the upstream. 0 keeps the system default (1024 on most images)."))
o.datatype = "uinteger"
o.placeholder = "4096"
o:depends("advanced", "1")
o = s:option(ListValue, "log_level", translate("Log level"))
o:value("debug", "debug")
o:value("info", "info")
o:value("warn", "warn")
o:value("error", "error")
o.default = "info"
o.rmempty = false
o:depends("advanced", "1")
return m
