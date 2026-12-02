-- Included at the top of every test file (after BEGIN). Each test file runs
-- in one transaction that ends with ROLLBACK, so every file starts clean.

-- ok(cond, msg): fail the test when cond is not true.
CREATE FUNCTION pg_temp.ok(cond BOOLEAN, msg TEXT) RETURNS VOID LANGUAGE plpgsql AS $$
BEGIN
    IF cond IS NOT TRUE THEN RAISE EXCEPTION 'FAIL: %', msg; END IF;
END $$;

-- refuses(stmt, msg): the statement must raise an error. Runs in a
-- subtransaction, so the failure does not abort the test's transaction.
CREATE FUNCTION pg_temp.refuses(stmt TEXT, msg TEXT) RETURNS VOID LANGUAGE plpgsql AS $$
DECLARE
    refused BOOLEAN := false;
BEGIN
    BEGIN
        EXECUTE stmt;
    EXCEPTION WHEN OTHERS THEN
        refused := true;
    END;
    IF NOT refused THEN RAISE EXCEPTION 'FAIL: % (the statement was allowed)', msg; END IF;
END $$;

INSERT INTO users (id, name, public_key) VALUES ('usr_1', 'Shi', decode(repeat('11', 32), 'hex'));
INSERT INTO agents (id, user_id, name, public_key) VALUES ('agt_1', 'usr_1', 'shopper', decode(repeat('22', 32), 'hex'));
INSERT INTO mandates (id, version, user_id, agent_id, purpose, total_cap_paise, per_txn_cap_paise,
                      approval_threshold_paise, allowed_payees, allowed_categories, valid_from, valid_until, signature)
VALUES ('man_1', 1, 'usr_1', 'agt_1', 'weekly groceries', 200000, 80000, 50000,
        '{grocer@okaxis}', '{groceries}', '2026-12-01', '2026-12-08', decode(repeat('33', 64), 'hex'));
INSERT INTO payment_intents (id, agent_id, mandate_id, mandate_version, idempotency_key, payee_vpa, category, amount_paise)
VALUES ('int_test', 'agt_1', 'man_1', 1, 'k-1', 'grocer@okaxis', 'groceries', 45000),
       ('int_2',    'agt_1', 'man_1', 1, 'k-2', 'grocer@okaxis', 'groceries', 30000);
