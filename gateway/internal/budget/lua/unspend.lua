-- unspend: a settled payment was refunded, so its money no longer counts as spent.
-- KEYS: 1 budget:{m}  2 holds:{m}
-- ARGV: 1 now_ms  2 intent_id
-- Returns {outcome, amount given back}. Running it twice changes nothing.
-- A payment Redis doesn't show as settled (for example after a rebuild,
-- which already leaves reversed payments out) gives nothing back.
sweep(KEYS[1], KEYS[2], tonumber(ARGV[1]))
local intent = ARGV[2]
if redis.call('HEXISTS', KEYS[1], 'r:' .. intent) == 1 then
  return {'already_unspent', 0}
end
local amount = redis.call('HGET', KEYS[1], 's:' .. intent)
if not amount then
  return {'not_settled', 0}
end
redis.call('HINCRBY', KEYS[1], 'spent', '-' .. amount)
redis.call('HDEL', KEYS[1], 's:' .. intent)
redis.call('HSET', KEYS[1], 'r:' .. intent, amount)
return {'unspent', tonumber(amount)}
