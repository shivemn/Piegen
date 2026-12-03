-- release: the payment won't happen (denied, rejected, failed), so free its hold.
-- KEYS: 1 budget:{m}  2 holds:{m}
-- ARGV: 1 now_ms  2 intent_id
-- Returns {outcome, released amount}.
sweep(KEYS[1], KEYS[2], tonumber(ARGV[1]))
local held = redis.call('HGET', KEYS[1], 'h:' .. ARGV[2])
if not held then
  return {'no_hold', 0}
end
redis.call('HINCRBY', KEYS[1], 'held', '-' .. held)
redis.call('HDEL', KEYS[1], 'h:' .. ARGV[2])
redis.call('ZREM', KEYS[2], ARGV[2])
return {'released', tonumber(held)}
