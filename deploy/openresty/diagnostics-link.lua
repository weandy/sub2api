-- Optional set_by_lua_file. Do not intercept the site's WAF or read a body.
local function link()
    local v = ngx.var
    if v.sub2api_diag_enabled ~= "1" or v.server_port ~= "443" or
       (v.server_protocol ~= "HTTP/1.1" and v.server_protocol ~= "HTTP/2.0" and v.server_protocol ~= "HTTP/1.0") then
        return ""
    end
    local cache = package.loaded
    if cache.sub2api_link_key == nil then
        local file = io.open(ngx.arg[1], "rb")
        local key = file and file:read(33)
        if file then file:close() end
        cache.sub2api_link_key = key and #key == 32 and key or false
    end
    local key = cache.sub2api_link_key
    if not key then return "" end
    local ffi = require "ffi"
    if not cache.sub2api_link_pton then
        ffi.cdef "int inet_pton(int af, const char *src, void *dst);"
        cache.sub2api_link_pton = true
    end
    local function packed(ip)
        if not ip or #ip > 45 or ip:find("[^%x:%.]") then return nil end
        local addr = ffi.new("unsigned char[16]")
        if ffi.C.inet_pton(2, ip, addr) == 1 then
            return string.rep("\0", 10) .. "\255\255" .. ffi.string(addr, 4)
        end
        if ffi.C.inet_pton(10, ip, addr) == 1 then return ffi.string(addr, 16) end
    end
    local function tag(value)
        local raw = ngx.hmac_sha1(key, value):sub(1, 16)
        return (raw:gsub(".", function(c) return string.format("%02x", c:byte()) end))
    end
    local remote = packed(v.realip_remote_addr)
    if v.sub2api_cdn == "dooki" or v.sub2api_cdn == "axisnow" then
        v.sub2api_node_tag = tag("node:" .. remote):sub(1, 8)
        local id = v.http_x_s2_edge_id
        if v.sub2api_cdn == "dooki" and id and #id >= 8 and #id <= 128 and not id:find("[^%w_%-]") then
            v.sub2api_edge_tag = tag("dooki:" .. id)
        end
    end
    local tuple = remote .. packed(v.server_addr) .. v.realip_remote_port .. ":443"
    local exit
    if v.sub2api_diag_path == "direct" and v.sub2api_cdn == "direct" then
        exit = remote
    elseif v.sub2api_diag_path == "cloudflare" then
        exit = packed(v.http_cf_connecting_ip)
    end
    return tag("peer:" .. tuple) .. ":" .. tag("conn:" .. tuple .. ":" .. v.pid .. ":" .. v.connection)
        .. ":" .. (exit and tag("exit:" .. exit) or "")
end

local ok, result = pcall(link)
return ok and result or ""
