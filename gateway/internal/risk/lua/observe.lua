-- observe: fold one settled payment into the agent's history (Welford's
-- running mean and variance, so no list of amounts is kept).
-- KEYS: 1 feat:{agent}  2 payees:{agent}
-- ARGV: 1 amount (paise)  2 payee (lower case)  3 ttl_ms
local f = redis.call('HMGET', KEYS[1], 'n', 'mean', 'm2')
local n, mean, m2 = tonumber(f[1] or '0'), tonumber(f[2] or '0'), tonumber(f[3] or '0')
local x = tonumber(ARGV[1])
n = n + 1
local delta = x - mean
mean = mean + delta / n
m2 = m2 + delta * (x - mean)
redis.call('HSET', KEYS[1], 'n', n, 'mean', string.format('%.17g', mean), 'm2', string.format('%.17g', m2))
redis.call('SADD', KEYS[2], ARGV[2])
redis.call('PEXPIRE', KEYS[1], ARGV[3])
redis.call('PEXPIRE', KEYS[2], ARGV[3])
return n
