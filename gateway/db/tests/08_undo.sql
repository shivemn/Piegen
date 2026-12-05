-- Tasks 31-32: reversal plans record their runs, and a finished one is final.
BEGIN;
\ir _setup.inc

INSERT INTO reversal_plans (intent_id, kind, steps, reversible_until)
VALUES ('int_test', 'refund', '{"action": "upi.pay", "inverse": "upi.refund"}', now() + interval '7 days');

SELECT pg_temp.refuses($$UPDATE reversal_plans SET attempts = 1 WHERE intent_id = 'int_test'$$, 'an attempt with no requester');
SELECT pg_temp.refuses($$UPDATE reversal_plans SET attempts = 1, requested_via = 'agent', refund_ref = 'int_test-u1'
    WHERE intent_id = 'int_test'$$, 'an unknown requester');
SELECT pg_temp.refuses($$UPDATE reversal_plans SET attempts = -1 WHERE intent_id = 'int_test'$$, 'negative attempts');
SELECT pg_temp.refuses($$UPDATE reversal_plans SET reversible_until = now() + interval '1 year'
    WHERE intent_id = 'int_test'$$, 'stretching the undo window');
SELECT pg_temp.refuses($$UPDATE reversal_plans SET kind = 'none' WHERE intent_id = 'int_test'$$, 'changing what the plan undoes');

UPDATE reversal_plans SET status = 'executing', attempts = 1, requested_via = 'user', refund_ref = 'int_test-u1'
WHERE intent_id = 'int_test';
UPDATE reversal_plans SET status = 'done', refund_id = 'rfd_1' WHERE intent_id = 'int_test';
SELECT pg_temp.refuses($$UPDATE reversal_plans SET status = 'planned' WHERE intent_id = 'int_test'$$, 'reopening a done reversal');
SELECT pg_temp.ok((SELECT status = 'done' FROM reversal_plans WHERE intent_id = 'int_test'), 'done stays done');

-- The kill switch can cancel an approval; nothing else can claim to.
INSERT INTO approvals (intent_id, user_id, expires_at) VALUES ('int_test', 'usr_1', now() + interval '10 minutes');
SELECT pg_temp.refuses($$UPDATE approvals SET status = 'denied', decided_at = now(), decided_via = 'agent'
    WHERE intent_id = 'int_test'$$, 'an unknown decider');
UPDATE approvals SET status = 'denied', decided_at = now(), decided_via = 'contain' WHERE intent_id = 'int_test';

SELECT pg_temp.refuses($$INSERT INTO drills (inverse, ok, started_at, finished_at)
    VALUES ('upi.refund', true, now(), now() - interval '1 second')$$, 'a drill that ended before it began');

ROLLBACK;
