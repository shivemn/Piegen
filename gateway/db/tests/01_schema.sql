-- Task 5: the schema refuses bad data on its own, whatever the Go code does.
BEGIN;
\ir _setup.inc

-- Money and mandate rules
SELECT pg_temp.refuses($$INSERT INTO payment_intents (id, agent_id, mandate_id, mandate_version, idempotency_key, payee_vpa, amount_paise)
                         VALUES ('i0', 'agt_1', 'man_1', 1, 'k0', 'grocer@okaxis', 0)$$, 'zero amount');
SELECT pg_temp.refuses($$INSERT INTO payment_intents (id, agent_id, mandate_id, mandate_version, idempotency_key, payee_vpa, amount_paise)
                         VALUES ('i0', 'agt_1', 'man_1', 1, 'k0', 'not-a-vpa', 100)$$, 'payee without @');
SELECT pg_temp.refuses($$INSERT INTO payment_intents (id, agent_id, mandate_id, mandate_version, idempotency_key, payee_vpa, amount_paise)
                         VALUES ('i0', 'agt_1', 'man_1', 2, 'k0', 'grocer@okaxis', 100)$$, 'intent against a mandate version that does not exist');
SELECT pg_temp.refuses($$INSERT INTO payment_intents (id, agent_id, mandate_id, mandate_version, idempotency_key, payee_vpa, amount_paise, state)
                         VALUES ('i0', 'agt_1', 'man_1', 1, 'k0', 'grocer@okaxis', 100, 'paid')$$, 'unknown state');

-- Idempotency: one payment per (agent, key)
SELECT pg_temp.refuses($$INSERT INTO payment_intents (id, agent_id, mandate_id, mandate_version, idempotency_key, payee_vpa, amount_paise)
                         VALUES ('int_dup', 'agt_1', 'man_1', 1, 'k-1', 'grocer@okaxis', 100)$$, 'second intent with the same idempotency key');

SELECT pg_temp.refuses($$INSERT INTO mandates (id, version, user_id, agent_id, purpose, total_cap_paise, per_txn_cap_paise,
                         approval_threshold_paise, allowed_payees, valid_from, valid_until, signature)
                         VALUES ('m2', 1, 'usr_1', 'agt_1', 'x', 1000, 2000, 500, '{a@b}', now(), now() + interval '1 day', decode(repeat('00',64),'hex'))$$,
                       'per-payment cap above total cap');
SELECT pg_temp.refuses($$INSERT INTO mandates (id, version, user_id, agent_id, purpose, total_cap_paise, per_txn_cap_paise,
                         approval_threshold_paise, valid_from, valid_until, signature)
                         VALUES ('m2', 1, 'usr_1', 'agt_1', 'x', 1000, 500, 100, now(), now() + interval '1 day', decode(repeat('00',64),'hex'))$$,
                       'mandate with no payees and no categories');
SELECT pg_temp.refuses($$INSERT INTO mandates (id, version, user_id, agent_id, purpose, total_cap_paise, per_txn_cap_paise,
                         approval_threshold_paise, allowed_payees, valid_from, valid_until, signature)
                         VALUES ('m2', 1, 'usr_1', 'agt_1', 'x', 1000, 500, 100, '{a@b}', now(), now() + interval '91 days', decode(repeat('00',64),'hex'))$$,
                       'mandate window over 90 days');

-- Signed mandate terms are frozen; status can still change
SELECT pg_temp.refuses($$UPDATE mandates SET total_cap_paise = 2000000 WHERE id = 'man_1'$$, 'raising a signed cap');
SELECT pg_temp.refuses($$UPDATE mandates SET allowed_payees = allowed_payees || '{refund@scam}' WHERE id = 'man_1'$$, 'adding a payee to a signed mandate');
UPDATE mandates SET status = 'revoked' WHERE id = 'man_1';
SELECT pg_temp.ok((SELECT status FROM mandates WHERE id = 'man_1') = 'revoked', 'status change is allowed');

-- Decisions must explain every refusal
SELECT pg_temp.refuses($$INSERT INTO decisions (intent_id, verdict, policy_version, risk_score, model_version, latency_us)
                         VALUES ('int_test', 'deny', 'p1', 10, 'm1', 120)$$, 'deny without a reason');
INSERT INTO decisions (intent_id, verdict, reasons, policy_version, risk_score, model_version, latency_us)
VALUES ('int_test', 'deny', '{payee_not_in_mandate}', 'p1', 10, 'm1', 120);
SELECT pg_temp.refuses($$INSERT INTO decisions (intent_id, verdict, policy_version, risk_score, model_version, latency_us)
                         VALUES ('int_2', 'allow', 'p1', 101, 'm1', 120)$$, 'risk score over 100');

-- A refund plan needs a deadline
SELECT pg_temp.refuses($$INSERT INTO reversal_plans (intent_id, kind) VALUES ('int_2', 'refund')$$, 'refund plan without reversible_until');
INSERT INTO reversal_plans (intent_id, kind) VALUES ('int_2', 'none');

ROLLBACK;
