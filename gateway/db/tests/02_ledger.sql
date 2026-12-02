-- Task 6: the ledger only grows, every row extends the chain, and tampering
-- by someone who bypasses the triggers is still detected.
BEGIN;
\ir _setup.inc

-- The database hashes exactly like the Go code (same vector as
-- TestLedgerHashKnownVector in gateway/internal/domain/ledger_test.go).
SELECT pg_temp.ok(
    sha256(convert_to('{"amount_paise":45000}', 'UTF8'))
      = '\x822caf6d761342ec7ffb9b75d92dfb44fc82341475e1227db0fa225a914ba5cb'::bytea,
    'payload hash matches Go');
SELECT pg_temp.ok(
    ledger_row_hash(decode(repeat('00', 32), 'hex'), 1, 'int_test', 'settled',
                    sha256(convert_to('{"amount_paise":45000}', 'UTF8')))
      = '\xbde9a5f668339fdccd6415870a9192a7f86fb60ffec2f0e141bf57467a43b700'::bytea,
    'row hash matches Go');

-- Append three rows the way the gateway will.
CREATE FUNCTION pg_temp.append(intent TEXT, ev TEXT, payload TEXT) RETURNS VOID LANGUAGE plpgsql AS $$
DECLARE
    n  BIGINT;
    p  BYTEA;
    ph BYTEA := sha256(convert_to(payload, 'UTF8'));
BEGIN
    SELECT COALESCE(max(seq), 0) + 1 INTO n FROM ledger;
    SELECT COALESCE((SELECT hash FROM ledger WHERE seq = n - 1), decode(repeat('00', 32), 'hex')) INTO p;
    INSERT INTO ledger (seq, intent_id, event, payload_hash, prev_hash, hash)
    VALUES (n, intent, ev, ph, p, ledger_row_hash(p, n, intent, ev, ph));
END $$;

SELECT pg_temp.append('int_test', 'settled', '{"amount_paise":45000}');
SELECT pg_temp.append('int_test', 'reversed', '{"amount_paise":45000}');
SELECT pg_temp.append('int_2', 'settled', '{"amount_paise":30000}');

SELECT pg_temp.ok((SELECT hash FROM ledger WHERE seq = 2)
                  = '\x0462597ff9e7953264f4aa335c70c27cad376753c462b7320bcd1aec4e9f8670'::bytea, 'second row matches Go');
SELECT pg_temp.ok(ledger_first_broken_seq() IS NULL, 'intact chain verifies');

-- Rows that do not extend the chain are refused at insert time.
SELECT pg_temp.refuses($$INSERT INTO ledger (seq, intent_id, event, payload_hash, prev_hash, hash)
                         SELECT 6, 'int_2', 'failed', l.payload_hash, l.hash, ledger_row_hash(l.hash, 6, 'int_2', 'failed', l.payload_hash)
                         FROM ledger l WHERE seq = 3$$, 'skipping a sequence number');
SELECT pg_temp.refuses($$INSERT INTO ledger (seq, intent_id, event, payload_hash, prev_hash, hash)
                         SELECT 4, 'int_2', 'failed', l.payload_hash, decode(repeat('00',32),'hex'),
                                ledger_row_hash(decode(repeat('00',32),'hex'), 4, 'int_2', 'failed', l.payload_hash)
                         FROM ledger l WHERE seq = 3$$, 'pointing at the wrong previous row');
SELECT pg_temp.refuses($$INSERT INTO ledger (seq, intent_id, event, payload_hash, prev_hash, hash)
                         SELECT 4, 'int_2', 'failed', l.payload_hash, l.hash, l.hash
                         FROM ledger l WHERE seq = 3$$, 'a made-up hash');

-- Append-only: no updates, deletes or truncates.
SELECT pg_temp.refuses($$UPDATE ledger SET event = 'failed' WHERE seq = 1$$, 'UPDATE on the ledger');
SELECT pg_temp.refuses($$DELETE FROM ledger WHERE seq = 3$$, 'DELETE on the ledger');
SELECT pg_temp.refuses($$TRUNCATE ledger$$, 'TRUNCATE on the ledger');
SELECT pg_temp.ok((SELECT count(*) FROM ledger) = 3, 'all three rows survive');

-- Someone with owner rights switches the guard off and edits history.
-- The chain still gives them away.
ALTER TABLE ledger DISABLE TRIGGER ledger_no_update_or_delete;
UPDATE ledger SET event = 'failed' WHERE seq = 2;
SELECT pg_temp.ok(ledger_first_broken_seq() = 2, 'edited row is found');

-- Even a careful forger who recomputes the edited row's hash breaks the next row.
UPDATE ledger SET hash = ledger_row_hash(prev_hash, seq, intent_id, event, payload_hash) WHERE seq = 2;
SELECT pg_temp.ok(ledger_first_broken_seq() = 3, 'rewritten row breaks the link after it');
ALTER TABLE ledger ENABLE TRIGGER ledger_no_update_or_delete;

ROLLBACK;
