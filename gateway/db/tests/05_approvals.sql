-- Task 28: approvals are decided once, by the right rules.
BEGIN;
\ir _setup.inc

INSERT INTO approvals (intent_id, user_id, expires_at) VALUES ('int_test', 'usr_1', now() + interval '10 minutes');
SELECT pg_temp.ok((SELECT status FROM approvals WHERE intent_id = 'int_test') = 'pending', 'starts pending');

SELECT pg_temp.refuses($$INSERT INTO approvals (intent_id, user_id, expires_at) VALUES ('int_test', 'usr_1', now() + interval '1 hour')$$,
                       'a second approval for the same payment');
SELECT pg_temp.refuses($$UPDATE approvals SET status = 'approved' WHERE intent_id = 'int_test'$$,
                       'approved without a time and a channel');
SELECT pg_temp.refuses($$UPDATE approvals SET status = 'expired', decided_at = now(), decided_via = 'push' WHERE intent_id = 'int_test'$$,
                       'expired by something other than expiry');
SELECT pg_temp.refuses($$UPDATE approvals SET expires_at = now() + interval '1 day' WHERE intent_id = 'int_test'$$,
                       'moving the expiry');

UPDATE approvals SET status = 'approved', decided_at = now(), decided_via = 'push' WHERE intent_id = 'int_test';
SELECT pg_temp.refuses($$UPDATE approvals SET status = 'denied', decided_at = now(), decided_via = 'inbox' WHERE intent_id = 'int_test'$$,
                       'changing a decided approval');
SELECT pg_temp.refuses($$DELETE FROM approvals WHERE intent_id = 'int_test'$$, 'deleting a decided approval');
INSERT INTO approvals (intent_id, user_id, expires_at) VALUES ('int_2', 'usr_1', now() + interval '10 minutes');
SELECT pg_temp.refuses($$DELETE FROM approvals WHERE intent_id = 'int_2'$$, 'deleting a pending approval');
SELECT pg_temp.refuses($$INSERT INTO approvals (intent_id, user_id, expires_at, created_at) VALUES ('int_2', 'usr_1', now() - interval '1 minute', now())$$,
                       'expiring before it was created');

ROLLBACK;
