-- Shared prelude, prepended to every budget script.
--
-- Amounts stay strings whenever they go back to Redis, so HINCRBY sees exact
-- integers. Arithmetic in Lua uses doubles, which is exact because the Go
-- side caps every amount at budget.MaxAmount (far below 2^53).
--
-- A hold lives in two places in the same slot ({mandate_id} hash tag):
--   budget:{m}  hash   spent, held, h:<intent> = held paise, s:<intent> = settled paise
--   holds:{m}   zset   <intent> scored by expiry time in ms
-- Expired holds are dropped lazily by sweep(), so a crashed approval never
-- locks the budget, and no script depends on Redis key expiry or the clock.

local function sweep(budget, holds, now)
  local expired = redis.call('ZRANGEBYSCORE', holds, '-inf', now, 'LIMIT', 0, 100)
  for _, id in ipairs(expired) do
    local amt = redis.call('HGET', budget, 'h:' .. id)
    if amt then
      redis.call('HINCRBY', budget, 'held', '-' .. amt)
      redis.call('HDEL', budget, 'h:' .. id)
    end
    redis.call('ZREM', holds, id)
  end
end

local function totals(budget)
  local v = redis.call('HMGET', budget, 'spent', 'held')
  return tonumber(v[1] or '0'), tonumber(v[2] or '0')
end
