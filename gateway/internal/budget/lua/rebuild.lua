-- rebuild: replace a mandate's budget with what Postgres says, the source of truth.
-- KEYS: 1 budget:{m}  2 holds:{m}
-- ARGV: 1 now_ms  2 snapshot_ms (when Postgres was read)  3 hold_ttl_ms  4 spent
--       then: n, n x (intent, settled amount)
--       then: n, n x (intent, held amount, expires_ms)
--       then: n, n x intent still being decided (state "received")
-- Returns {spent, held}.
--
-- Two kinds of hold exist in Redis that the snapshot can't show, and both
-- are kept: holds for payments still being decided (Postgres has them as
-- "received"), and holds placed after the snapshot was read.
local now, snap, ttl = tonumber(ARGV[1]), tonumber(ARGV[2]), tonumber(ARGV[3])
local spent = ARGV[4]
local i = 5

local settled, is_settled = {}, {}
for _ = 1, tonumber(ARGV[i]) do
  settled[#settled + 1] = {ARGV[i + 1], ARGV[i + 2]}
  is_settled[ARGV[i + 1]] = true
  i = i + 2
end
i = i + 1
local holds = {}
for _ = 1, tonumber(ARGV[i]) do
  holds[#holds + 1] = {ARGV[i + 1], ARGV[i + 2], ARGV[i + 3]}
  i = i + 3
end
i = i + 1
local inflight = {}
for _ = 1, tonumber(ARGV[i]) do
  inflight[ARGV[i + 1]] = true
  i = i + 1
end

local carried = {}
local old = redis.call('ZRANGE', KEYS[2], 0, -1, 'WITHSCORES')
for j = 1, #old, 2 do
  local id, exp = old[j], tonumber(old[j + 1])
  if inflight[id] or exp - ttl >= snap then
    local amt = redis.call('HGET', KEYS[1], 'h:' .. id)
    if amt then
      carried[#carried + 1] = {id, amt, old[j + 1]}
    end
  end
end

redis.call('DEL', KEYS[1], KEYS[2])
redis.call('HSET', KEYS[1], 'spent', spent, 'held', 0)
for _, s in ipairs(settled) do
  redis.call('HSET', KEYS[1], 's:' .. s[1], s[2])
end

local held = 0
local function add(id, amt, exp)
  if is_settled[id] or tonumber(exp) <= now or redis.call('HEXISTS', KEYS[1], 'h:' .. id) == 1 then
    return
  end
  redis.call('HSET', KEYS[1], 'h:' .. id, amt)
  redis.call('ZADD', KEYS[2], exp, id)
  held = held + tonumber(amt)
end
for _, h in ipairs(holds) do add(h[1], h[2], h[3]) end
for _, c in ipairs(carried) do add(c[1], c[2], c[3]) end
redis.call('HSET', KEYS[1], 'held', held)
return {tonumber(spent), held}
