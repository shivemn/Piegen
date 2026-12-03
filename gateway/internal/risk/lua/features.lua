-- features: an agent's history for one payment, and record this attempt.
-- KEYS: 1 feat:{agent}  2 payees:{agent}  3 recent:{agent}
-- ARGV: 1 now_ms  2 burst_window_ms  3 payee (lower case)  4 intent_id
-- Returns {n, mean, m2, known_payee (0|1), attempts_in_window}; mean and m2
-- come back as strings because Redis truncates Lua numbers to integers.
local now, window = tonumber(ARGV[1]), tonumber(ARGV[2])
redis.call('ZREMRANGEBYSCORE', KEYS[3], '-inf', now - window)
redis.call('ZADD', KEYS[3], now, ARGV[4]) -- the same payment scored twice counts once
redis.call('PEXPIRE', KEYS[3], window)
local f = redis.call('HMGET', KEYS[1], 'n', 'mean', 'm2')
return {
  tonumber(f[1] or '0'), f[2] or '0', f[3] or '0',
  redis.call('SISMEMBER', KEYS[2], ARGV[3]),
  redis.call('ZCARD', KEYS[3]),
}
