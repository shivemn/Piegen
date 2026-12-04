-- Task 29: one-time codes and tokens stay one-time.
BEGIN;
\ir _setup.inc

INSERT INTO approvals (intent_id, user_id, expires_at) VALUES ('int_test', 'usr_1', now() + interval '10 minutes');
INSERT INTO approval_tokens (token_hash, intent_id, expires_at)
VALUES (sha256('t1'), 'int_test', now() + interval '10 minutes');

UPDATE approval_tokens SET used_at = now() WHERE token_hash = sha256('t1');
SELECT pg_temp.refuses($$UPDATE approval_tokens SET used_at = NULL WHERE token_hash = sha256('t1')$$, 'un-using a token');
SELECT pg_temp.refuses($$UPDATE approval_tokens SET used_at = now() WHERE token_hash = sha256('t1')$$, 'using a token twice');
SELECT pg_temp.refuses($$INSERT INTO approval_tokens (token_hash, intent_id, expires_at) VALUES ('short', 'int_test', now() + interval '1 minute')$$,
                       'a token hash that is not SHA-256 sized');
SELECT pg_temp.refuses($$INSERT INTO approval_tokens (token_hash, intent_id, expires_at) VALUES (sha256('t2'), 'int_2', now() + interval '1 minute')$$,
                       'a token for a payment with no approval');

INSERT INTO push_pairings (code_hash, user_id, expires_at) VALUES (sha256('c1'), 'usr_1', now() + interval '10 minutes');
UPDATE push_pairings SET used_at = now() WHERE code_hash = sha256('c1');
SELECT pg_temp.refuses($$UPDATE push_pairings SET used_at = now() WHERE code_hash = sha256('c1')$$, 'using a pairing code twice');

INSERT INTO push_subscriptions (id, user_id, endpoint, p256dh, auth)
VALUES ('psub_1', 'usr_1', 'https://fcm.googleapis.com/fcm/send/abc', decode(repeat('04', 65), 'hex'), decode(repeat('07', 16), 'hex'));
SELECT pg_temp.refuses($$INSERT INTO push_subscriptions (id, user_id, endpoint, p256dh, auth)
                         VALUES ('psub_2', 'usr_1', 'https://fcm.googleapis.com/fcm/send/abc', decode(repeat('04', 65), 'hex'), decode(repeat('07', 16), 'hex'))$$,
                       'the same browser twice');
SELECT pg_temp.refuses($$INSERT INTO push_subscriptions (id, user_id, endpoint, p256dh, auth)
                         VALUES ('psub_3', 'usr_1', 'javascript:alert(1)', decode(repeat('04', 65), 'hex'), decode(repeat('07', 16), 'hex'))$$,
                       'an endpoint that is not http(s)');

ROLLBACK;
