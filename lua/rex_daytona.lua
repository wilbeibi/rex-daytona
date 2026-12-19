-- rex_daytona.lua: Rex command-palette picker for Daytona v2 sandboxes.
--
-- Usage in ~/.config/rex/init.lua (replace the checkout path with yours):
--   local home = os.getenv("HOME")
--   package.path = home .. "/src/rex-daytona/lua/?.lua;" .. package.path
--   require("rex_daytona").setup({
--     bin = home .. "/.local/bin/rex-daytona",
--     key = "cmd+shift+d",
--   })

local M = {}

local function run_cli(bin, args, timeout)
  local argv = { bin }
  for _, a in ipairs(args) do
    argv[#argv + 1] = a
  end
  local res = rex.exec(argv, { timeout = timeout or 90 })
  if not res or res.code ~= 0 then
    local msg = (res and res.stderr ~= "" and res.stderr) or (res and res.stdout) or "command failed"
    error("rex-daytona " .. table.concat(args, " ") .. ": " .. msg)
  end
  return res.stdout
end

local function state_icon(state)
  if state == "started" then return "bolt" end
  if state == "paused" then return "moon" end
  return "cloud"
end

local function trim(s)
  return (s:gsub("^%s+", ""):gsub("%s+$", ""))
end

local function connect_host(host)
  if host and host ~= "" then
    rex.client.queue("client.host.connect", { host = host })
  end
end

function M.setup(opts)
  opts = opts or {}
  local bin = opts.bin or "rex-daytona"

  rex.action{
    name = "daytona_sandboxes",
    title = "Daytona Sandboxes…",
    keywords = "daytona sandbox cloud computer vm fork pause extend",
    run = function()
      local raw = run_cli(bin, { "ls", "--json" }, 15)
      local list = rex.json.decode(raw) or {}

      local items = {
        { id = "__new__", title = "+ New Daytona sandbox…", subtitle = "Create or reconnect to a persistent Linux cloud computer", icon = "plus" },
      }
      local by_key = {}
      for _, sb in ipairs(list) do
        local key = sb.name or sb.id
        by_key[key] = sb
        local sub = string.format("%s · %s · %s", sb.state or "unknown", sb.region or "default", sb.id or "")
        items[#items + 1] = {
          id = key,
          title = key,
          subtitle = sub,
          icon = state_icon(sb.state),
        }
      end

      local choice = rex.ui.pick{
        title = "Daytona Sandboxes",
        placeholder = "Filter sandboxes",
        items = items,
      }
      if not choice then return end

      if choice == "__new__" then
        local name = rex.ui.input{
          title = "Daytona sandbox name",
          placeholder = "e.g. dev1 (leave blank to auto-name)",
        }
        if name == nil then return end
        local args = { "up", "--json" }
        if name ~= "" then args[#args + 1] = name end
        local out = run_cli(bin, args, 180)
        local res = rex.json.decode(out)
        if res and res.host then
          connect_host(res.host)
        end
        return
      end

      local sb = by_key[choice] or {}
      local host = sb.rex_host or ("daytona-" .. choice)

      local action = rex.ui.pick{
        title = choice,
        placeholder = "Choose action",
        items = {
          { id = "open", title = "Open / Connect", subtitle = "Connect in Rex; a paused sandbox wakes on connect", icon = "terminal" },
          { id = "extend", title = "Extend lifetime (+2h)", subtitle = "Add 2 hours in place without interrupting terminals", icon = "clock" },
          { id = "fork", title = "Fork (with memory)…", subtitle = "Clone live memory + disk into a new sandbox", icon = "branch" },
          { id = "pause", title = "Pause", subtitle = "Freeze memory + processes to stop compute billing", icon = "moon" },
          { id = "preview", title = "Preview port…", subtitle = "Generate a signed preview URL and open in browser", icon = "globe" },
          { id = "rm", title = "Delete…", subtitle = "Permanently delete sandbox and clean up Rex host", icon = "trash" },
        },
      }
      if not action then return end

      if action == "open" then
        if sb.ssh_ready then
          -- This machine has the ssh entry: ssh renews the token and Daytona wakes
          -- the sandbox on connect, so there is nothing for the CLI to do first.
          connect_host(host)
        else
          local out = run_cli(bin, { "open", "--json", choice }, 120)
          local res = rex.json.decode(out)
          connect_host((res and res.host) or host)
        end
      elseif action == "extend" then
        run_cli(bin, { "extend", "--by", "2h", choice }, 30)
      elseif action == "fork" then
        local new_name = rex.ui.input{
          title = "Fork name",
          placeholder = choice .. "-fork",
          value = choice .. "-fork",
        }
        if not new_name or new_name == "" then return end
        local out = run_cli(bin, { "fork", "--json", choice, new_name }, 120)
        local res = rex.json.decode(out)
        if res and res.host then
          connect_host(res.host)
        end
      elseif action == "pause" then
        rex.client.queue("client.host.disconnect", { host = host })
        run_cli(bin, { "pause", choice }, 60)
      elseif action == "preview" then
        local port = rex.ui.input{
          title = "Port to preview",
          placeholder = "8080",
          value = "8080",
        }
        if not port or port == "" then return end
        local url = trim(run_cli(bin, { "preview", choice, port }, 30))
        if url ~= "" then
          rex.client.queue("client.url.open", { url = url })
        end
      elseif action == "rm" then
        local confirm = rex.ui.pick{
          title = "Permanently delete " .. choice .. "?",
          placeholder = "Confirm deletion",
          items = {
            { id = "cancel", title = "Cancel", subtitle = "Keep sandbox and files", icon = "xmark" },
            { id = "delete", title = "Delete permanently", subtitle = "Destroys sandbox, disk, SSH config, and Rex host", icon = "trash" },
          },
        }
        if confirm == "delete" then
          rex.client.queue("client.host.disconnect", { host = host })
          run_cli(bin, { "rm", "--yes", choice }, 60)
        end
      end
    end,
  }

  if opts.key then
    rex.bind(opts.key, "daytona_sandboxes")
  end
end

return M
