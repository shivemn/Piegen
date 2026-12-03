-- state: spent and held for one mandate, after dropping expired holds.
-- KEYS: 1 budget:{m}  2 holds:{m}
-- ARGV: 1 now_ms
-- Returns {spent, held}.
sweep(KEYS[1], KEYS[2], tonumber(ARGV[1]))
local spent, held = totals(KEYS[1])
return {spent, held}
