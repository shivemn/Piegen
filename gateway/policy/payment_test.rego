package piegen.payment_test

import data.piegen.payment

# A payment the mandate clearly allows; each test changes one thing.
base := {
	"now": "2026-12-03T12:00:00Z",
	"agent": {"id": "agt_shopper", "status": "active"},
	"mandate": {
		"id": "man_weekly01", "version": 1, "agent_id": "agt_shopper", "status": "active",
		"per_txn_cap_paise": 80000, "approval_threshold_paise": 50000,
		"allowed_payees": ["grocer@okaxis"], "allowed_categories": ["groceries"],
		"valid_from": "2026-12-01T00:00:00Z", "valid_until": "2026-12-08T00:00:00Z",
	},
	"payment": {"payee_vpa": "grocer@okaxis", "category": "groceries", "amount_paise": 45000},
}

with_payment(fields) := object.union(base, {"payment": object.union(base.payment, fields)})

with_mandate(fields) := object.union(base, {"mandate": object.union(base.mandate, fields)})

decide(x) := d if {
	d := payment.decision with input as x
}

test_listed_payee_is_allowed if decide(base) == {"verdict": "allow", "reasons": []}

test_allowed_category_covers_unlisted_payee if {
	decide(with_payment({"payee_vpa": "newshop@okicici"})).verdict == "allow"
}

test_payee_match_ignores_case if decide(with_payment({"payee_vpa": "Grocer@OKAXIS", "category": ""})).verdict == "allow"

test_unknown_payee_in_unknown_category_is_denied if {
	decide(with_payment({"payee_vpa": "refund@scam", "category": "electronics"})) == {"verdict": "deny", "reasons": ["payee_not_in_mandate"]}
}

test_empty_category_never_matches if {
	decide(with_payment({"payee_vpa": "refund@scam", "category": ""})).reasons == ["payee_not_in_mandate"]
}

test_exactly_the_per_payment_cap_is_allowed_with_approval if {
	decide(with_payment({"amount_paise": 80000})) == {"verdict": "require_approval", "reasons": ["over_approval_threshold"]}
}

test_one_paisa_over_the_cap_is_denied if {
	decide(with_payment({"amount_paise": 80001})).reasons == ["over_per_payment_cap"]
}

test_exactly_the_approval_threshold_needs_no_approval if {
	decide(with_payment({"amount_paise": 50000})).verdict == "allow"
}

test_one_paisa_over_the_threshold_needs_approval if {
	decide(with_payment({"amount_paise": 50001})).verdict == "require_approval"
}

test_zero_or_negative_amount_is_denied if {
	decide(with_payment({"amount_paise": 0})).reasons == ["over_per_payment_cap"]
	decide(with_payment({"amount_paise": -5})).verdict == "deny"
}

test_deny_wins_over_approval if {
	d := decide(with_payment({"payee_vpa": "refund@scam", "category": "electronics", "amount_paise": 60000}))
	d == {"verdict": "deny", "reasons": ["payee_not_in_mandate"]}
}

test_window_start_is_inclusive_end_is_exclusive if {
	decide(object.union(base, {"now": "2026-12-01T00:00:00Z"})).verdict == "allow"
	decide(object.union(base, {"now": "2026-12-08T00:00:00Z"})).reasons == ["mandate_not_usable"]
	decide(object.union(base, {"now": "2026-11-30T23:59:59Z"})).reasons == ["mandate_not_usable"]
}

test_revoked_or_superseded_mandate_is_denied if {
	decide(with_mandate({"status": "revoked"})).reasons == ["mandate_not_usable"]
	decide(with_mandate({"status": "superseded"})).reasons == ["mandate_not_usable"]
}

test_another_agents_mandate_is_denied if {
	decide(with_mandate({"agent_id": "agt_other"})).reasons == ["mandate_not_usable"]
}

test_suspended_agent_is_denied if {
	decide(object.union(base, {"agent": {"id": "agt_shopper", "status": "suspended"}})).reasons == ["agent_not_active"]
}

test_several_reasons_are_all_reported_sorted if {
	x := object.union(with_payment({"payee_vpa": "refund@scam", "category": "x", "amount_paise": 999999}), {"agent": {"id": "agt_shopper", "status": "suspended"}})
	decide(x).reasons == ["agent_not_active", "over_per_payment_cap", "payee_not_in_mandate"]
}

test_missing_mandate_fails_closed if {
	d := decide(object.remove(base, ["mandate"]))
	d.verdict == "deny"
}

test_missing_payment_fails_closed if decide(object.remove(base, ["payment"])).verdict == "deny"

test_empty_input_fails_closed if decide({}).verdict == "deny"

# Recent payments (split payments and loops).

with_recent(list) := object.union(base, {"recent": list})

test_no_recent_payments_changes_nothing if {
	decide(with_recent([])) == {"verdict": "allow", "reasons": []}
}

test_recent_spend_under_the_threshold_is_allowed if {
	decide(with_recent([{"payee_vpa": "dairy@ybl", "amount_paise": 5000}])).verdict == "allow" # 50 + 450 = 500
}

test_splitting_past_the_threshold_needs_approval if {
	d := decide(with_recent([{"payee_vpa": "grocer@okaxis", "amount_paise": 49000}, {"payee_vpa": "dairy@ybl", "amount_paise": 1000}]))
	d == {"verdict": "require_approval", "reasons": ["split_over_threshold"]}
}

test_one_paisa_past_the_threshold_with_recent_needs_approval if {
	decide(with_recent([{"payee_vpa": "dairy@ybl", "amount_paise": 5001}])).reasons == ["split_over_threshold"]
}

test_same_amount_to_same_payee_again_needs_approval if {
	d := decide(object.union(with_payment({"amount_paise": 6800}), {"recent": [{"payee_vpa": "GROCER@okaxis", "amount_paise": 6800}]}))
	d == {"verdict": "require_approval", "reasons": ["repeat_payment"]}
}

test_same_amount_to_another_payee_is_not_a_repeat if {
	decide(object.union(with_payment({"amount_paise": 6800}), {"recent": [{"payee_vpa": "dairy@ybl", "amount_paise": 6800}]})).verdict == "allow"
}

test_a_payment_over_the_threshold_is_not_also_a_split if {
	d := decide(object.union(with_payment({"amount_paise": 60000}), {"recent": [{"payee_vpa": "dairy@ybl", "amount_paise": 100}]}))
	d.reasons == ["over_approval_threshold"]
}

test_recent_payments_never_turn_a_deny_into_approval if {
	d := decide(object.union(with_payment({"payee_vpa": "refund@scam", "category": ""}), {"recent": [{"payee_vpa": "refund@scam", "amount_paise": 45000}]}))
	d.verdict == "deny"
}
