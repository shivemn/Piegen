-- Task 14: versions replace each other; only one is active at a time.
BEGIN;
\ir _setup.inc

-- Version 2 of man_1, signed separately.
INSERT INTO mandates (id, version, user_id, agent_id, purpose, total_cap_paise, per_txn_cap_paise,
                      approval_threshold_paise, allowed_payees, allowed_categories, valid_from, valid_until, signature)
SELECT id, 2, user_id, agent_id, purpose, 300000, per_txn_cap_paise, approval_threshold_paise,
       allowed_payees, allowed_categories, valid_from, valid_until, decode(repeat('44', 64), 'hex')
FROM mandates WHERE id = 'man_1' AND version = 1
ON CONFLICT DO NOTHING;
SELECT pg_temp.ok((SELECT count(*) FROM mandates WHERE id = 'man_1') = 1,
                  'two active versions are refused (the insert above must not land)');

SELECT pg_temp.refuses($$INSERT INTO mandates (id, version, user_id, agent_id, purpose, total_cap_paise, per_txn_cap_paise,
                         approval_threshold_paise, allowed_payees, valid_from, valid_until, signature)
                         SELECT id, 2, user_id, agent_id, purpose, 300000, per_txn_cap_paise, approval_threshold_paise,
                                allowed_payees, valid_from, valid_until, decode(repeat('44', 64), 'hex')
                         FROM mandates WHERE id = 'man_1'$$, 'a second active version');

UPDATE mandates SET status = 'superseded' WHERE id = 'man_1' AND version = 1;
INSERT INTO mandates (id, version, user_id, agent_id, purpose, total_cap_paise, per_txn_cap_paise,
                      approval_threshold_paise, allowed_payees, allowed_categories, valid_from, valid_until, signature)
SELECT id, 2, user_id, agent_id, purpose, 300000, per_txn_cap_paise, approval_threshold_paise,
       allowed_payees, allowed_categories, valid_from, valid_until, decode(repeat('44', 64), 'hex')
FROM mandates WHERE id = 'man_1' AND version = 1;

SELECT pg_temp.ok((SELECT string_agg(version || ':' || status, ',' ORDER BY version) FROM mandates WHERE id = 'man_1')
                  = '1:superseded,2:active', 'v1 superseded, v2 active');
SELECT pg_temp.refuses($$UPDATE mandates SET total_cap_paise = 1 WHERE id = 'man_1' AND version = 2$$,
                       'the new version is just as frozen');
SELECT pg_temp.refuses($$UPDATE mandates SET status = 'paused' WHERE id = 'man_1' AND version = 2$$, 'unknown status');

ROLLBACK;
