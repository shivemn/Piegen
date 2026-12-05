-- Task 30: PINs are stored hashed, and step-up is fixed per approval.
BEGIN;
\ir _setup.inc

SELECT pg_temp.refuses($$UPDATE users SET pin_hash = '1234' WHERE id = 'usr_1'$$, 'a PIN stored in the clear');
UPDATE users SET pin_hash = 'pbkdf2-sha256$600000$c2FsdA$aGFzaA' WHERE id = 'usr_1';
SELECT pg_temp.refuses($$UPDATE users SET pin_failures = -1 WHERE id = 'usr_1'$$, 'a negative failure count');

INSERT INTO approvals (intent_id, user_id, expires_at, step_up) VALUES ('int_test', 'usr_1', now() + interval '10 minutes', true);
SELECT pg_temp.refuses($$UPDATE approvals SET step_up = false WHERE intent_id = 'int_test'$$, 'dropping step-up from a waiting approval');
SELECT pg_temp.ok((SELECT step_up FROM approvals WHERE intent_id = 'int_test'), 'step-up kept');

ROLLBACK;
