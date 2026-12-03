-- reserve: idempotency, rate limit and budget hold in one atomic step.
-- KEYS: 1 idem:{agent}:<key>  2 rate:{agent}  3 budget:{m}  4 holds:{m}
-- ARGV: 1 now_ms  2 intent_id  3 amount  4 cap  5 rate_limit
--       6 rate_window_ms  7 hold_ttl_ms  8 idem_ttl_ms
-- Returns {outcome, intent_id, remaining, retry_after_ms, replay(0|1)}.
local now, intent = tonumber(ARGV[1]), ARGV[2]
local amount, cap = tonumber(ARGV[3]), tonumber(ARGV[4])
local limit, window = tonumber(ARGV[5]), tonumber(ARGV[6])

-- 1. A retried call gets the first answer back and never holds twice.
local first = redis.call('HMGET', KEYS[1], 'outcome', 'intent', 'remaining')
if first[1] then
  return {first[1], first[2], tonumber(first[3]), 0, 1}
end

-- 2. Sliding window of attempts per agent. Every attempt counts, including
-- ones the budget refuses, so a runaway loop is stopped either way.
redis.call('ZREMRANGEBYSCORE', KEYS[2], '-inf', now - window)
if redis.call('ZCARD', KEYS[2]) >= limit then
  local oldest = redis.call('ZRANGE', KEYS[2], 0, 0, 'WITHSCORES')
  local wait = tonumber(oldest[2]) + window - now
  if wait < 1 then wait = 1 end
  return {'rate_limited', intent, 0, wait, 0} -- not stored: a later retry may pass
end
redis.call('ZADD', KEYS[2], now, intent)
redis.call('PEXPIRE', KEYS[2], window)

-- 3. Budget: spent + held + amount must stay within the cap.
sweep(KEYS[3], KEYS[4], now)
local spent, held = totals(KEYS[3])
local remaining = cap - spent - held
local outcome = 'held'
if redis.call('HEXISTS', KEYS[3], 'h:' .. intent) == 1 then
  return {'held', intent, remaining, 0, 1} -- same payment under another key
elseif amount > remaining then
  outcome = 'over_budget'
else
  redis.call('HINCRBY', KEYS[3], 'held', ARGV[3])
  redis.call('HSET', KEYS[3], 'h:' .. intent, ARGV[3])
  redis.call('ZADD', KEYS[4], now + tonumber(ARGV[7]), intent)
  remaining = remaining - amount
end
redis.call('HSET', KEYS[1], 'outcome', outcome, 'intent', intent, 'remaining', remaining)
redis.call('PEXPIRE', KEYS[1], ARGV[8])
return {outcome, intent, remaining, 0, 0}
