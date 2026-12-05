-- settle: the rail confirmed the payment, so its hold becomes spent.
-- KEYS: 1 budget:{m}  2 holds:{m}
-- ARGV: 1 now_ms  2 intent_id  3 settled amount
-- Returns {outcome, spent}. Settling twice changes nothing, so a duplicate
-- webhook can't count a payment twice, nor a refunded one again. A payment whose hold already expired
-- is still counted: spent must match what actually left the account.
sweep(KEYS[1], KEYS[2], tonumber(ARGV[1]))
local intent = ARGV[2]
local outcome = 'settled'
if redis.call('HEXISTS', KEYS[1], 's:' .. intent) == 1 or redis.call('HEXISTS', KEYS[1], 'r:' .. intent) == 1 then
  outcome = 'already_settled'
else
  local held = redis.call('HGET', KEYS[1], 'h:' .. intent)
  if held then
    redis.call('HINCRBY', KEYS[1], 'held', '-' .. held)
    redis.call('HDEL', KEYS[1], 'h:' .. intent)
    redis.call('ZREM', KEYS[2], intent)
  else
    outcome = 'settled_without_hold'
  end
  redis.call('HINCRBY', KEYS[1], 'spent', ARGV[3])
  redis.call('HSET', KEYS[1], 's:' .. intent, ARGV[3])
end
local spent = totals(KEYS[1])
return {outcome, spent}
