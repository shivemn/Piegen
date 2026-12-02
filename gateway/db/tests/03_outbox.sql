-- Task 7 (database side): events commit or vanish with their state change,
-- unpublished events are claimed in order, and two drainers never claim the
-- same event at once.
BEGIN;
\ir _setup.inc

-- An event written in a rolled-back transaction never exists.
SAVEPOINT before_failed_change;
UPDATE payment_intents SET state = 'authorised' WHERE id = 'int_test';
INSERT INTO outbox (topic, payload) VALUES ('piegen.intent.decided', '{"intent":"int_test"}');
ROLLBACK TO SAVEPOINT before_failed_change;
SELECT pg_temp.ok((SELECT count(*) FROM outbox) = 0, 'event rolled back with its state change');

-- Topics are dotted lowercase names, as NATS subjects.
SELECT pg_temp.refuses($$INSERT INTO outbox (topic, payload) VALUES ('Intent Decided', '{}')$$, 'topic with spaces');
SELECT pg_temp.refuses($$INSERT INTO outbox (topic, payload) VALUES ('piegen', '{}')$$, 'topic with one part');

INSERT INTO outbox (topic, payload)
SELECT 'piegen.intent.decided', jsonb_build_object('n', g) FROM generate_series(1, 5) g;

-- The drainer's claim query: oldest unpublished first, locked, skipping rows
-- another drainer holds. (Two sessions cannot be shown inside one test
-- transaction; run_sql_tests.sh checks that part with two real sessions.)
SELECT pg_temp.ok(
    (SELECT array_agg((payload->>'n')::int ORDER BY id)
     FROM (SELECT id, payload FROM outbox WHERE published_at IS NULL ORDER BY id LIMIT 3 FOR UPDATE SKIP LOCKED) c)
    = '{1,2,3}', 'claims the oldest three');

UPDATE outbox SET published_at = now(), attempts = attempts + 1
WHERE id IN (SELECT id FROM outbox WHERE published_at IS NULL ORDER BY id LIMIT 3);
SELECT pg_temp.ok((SELECT count(*) FROM outbox WHERE published_at IS NULL) = 2, 'two left to publish');
SELECT pg_temp.ok(
    (SELECT array_agg((payload->>'n')::int ORDER BY id) FROM outbox WHERE published_at IS NULL) = '{4,5}',
    'the remaining ones are the newest');

ROLLBACK;
