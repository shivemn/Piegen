# Payment policy: is this payment allowed by the mandate the user signed?
#
# Input (built by the gateway, see gateway/internal/policy):
#   now      RFC 3339 time of the decision
#   agent    {id, status}
#   mandate  {id, version, agent_id, status, per_txn_cap_paise, approval_threshold_paise,
#             allowed_payees, allowed_categories, valid_from, valid_until}
#   payment  {payee_vpa, category, amount_paise}; category is the payee's
#            verified category from the merchant directory, never the agent's claim
#   recent   [{payee_vpa, amount_paise}]: this agent's other payments in the
#            last few minutes that moved or are moving money
#
# Output: data.piegen.payment.decision = {verdict, reasons}
#   verdict  "deny" if any deny rule fires, else "require_approval" if any
#            approval rule fires, else "allow"
#   reasons  sorted reason codes; the same codes as gateway/internal/domain
#
# Missing or malformed input never allows a payment: every allow depends on
# a rule that needs the field to be present.
package piegen.payment

deny contains "agent_not_active" if input.agent.status != "active"

deny contains "mandate_not_usable" if input.mandate.status != "active"

deny contains "mandate_not_usable" if not in_window

deny contains "mandate_not_usable" if input.mandate.agent_id != input.agent.id

deny contains "payee_not_in_mandate" if not payee_allowed

deny contains "over_per_payment_cap" if not within_per_payment_cap

approval contains "over_approval_threshold" if input.payment.amount_paise > input.mandate.approval_threshold_paise

# Splitting a big payment into small ones (or a loop) doesn't dodge the
# threshold: the agent's last few minutes of payments count with this one.
approval contains "split_over_threshold" if {
	input.payment.amount_paise <= input.mandate.approval_threshold_paise
	count(input.recent) > 0
	sum([r.amount_paise | some r in input.recent]) + input.payment.amount_paise > input.mandate.approval_threshold_paise
}

# The same amount to the same payee again within minutes is usually a retry
# loop or a double order.
approval contains "repeat_payment" if {
	some r in input.recent
	lower(r.payee_vpa) == lower(input.payment.payee_vpa)
	r.amount_paise == input.payment.amount_paise
}

in_window if {
	now := time.parse_rfc3339_ns(input.now)
	now >= time.parse_rfc3339_ns(input.mandate.valid_from)
	now < time.parse_rfc3339_ns(input.mandate.valid_until)
}

# UPI IDs compare case-insensitively.
payee_allowed if {
	some p in input.mandate.allowed_payees
	lower(p) == lower(input.payment.payee_vpa)
}

payee_allowed if {
	input.payment.category != ""
	input.payment.category in input.mandate.allowed_categories
}

within_per_payment_cap if {
	input.payment.amount_paise > 0
	input.payment.amount_paise <= input.mandate.per_txn_cap_paise
}

decision := {"verdict": "deny", "reasons": sort(deny)} if count(deny) > 0

decision := {"verdict": "require_approval", "reasons": sort(approval)} if {
	count(deny) == 0
	count(approval) > 0
}

decision := {"verdict": "allow", "reasons": []} if {
	count(deny) == 0
	count(approval) == 0
}
