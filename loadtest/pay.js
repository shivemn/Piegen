// The Piegen load test. Run piegen-load prep first: it registers the agents,
// signs their mandates, and writes every request already signed (k6 has no
// Ed25519), then start this within a few minutes:
//
//	k6 run loadtest/pay.js
//
// Two scenarios, one after the other:
//   steady  a constant RATE requests a second for DURATION seconds, spread
//           over the steady agents (500/s from 100 agents by default)
//   burst   every burst agent sends all its payments at the same moment,
//           asking for about twice its mandate's cap
//
// GATEWAY (default http://127.0.0.1:8080) and RUN (default loadtest/run) can
// be set with -e. Run it from the repository root: the summary goes to
// RUN/k6.json for piegen-load report.
import http from 'k6/http';
import exec from 'k6/execution';
import { SharedArray } from 'k6/data';
import { check } from 'k6';
import { Trend } from 'k6/metrics';

// Allowed payments also wait for the rail to accept them, so they're timed
// apart from the denials, which stop at the gateway.
const allowedMs = new Trend('allowed_ms', true);

const GATEWAY = __ENV.GATEWAY || 'http://127.0.0.1:8080';
const RUN = __ENV.RUN || 'loadtest/run';
const plan = JSON.parse(open(`../${RUN}/plan.json`));
const steady = new SharedArray('steady', () => JSON.parse(open(`../${RUN}/steady.json`)));
const burst = new SharedArray('burst', () => JSON.parse(open(`../${RUN}/burst.json`)));

export const options = {
	discardResponseBodies: false,
	summaryTrendStats: ['avg', 'min', 'med', 'p(95)', 'p(99)', 'max'],
	scenarios: {
		steady: {
			executor: 'constant-arrival-rate',
			exec: 'steadyPay',
			rate: plan.rate,
			timeUnit: '1s',
			duration: `${plan.duration_s}s`,
			preAllocatedVUs: 100,
			maxVUs: 400
		},
		burst: {
			executor: 'per-vu-iterations',
			exec: 'burstPay',
			vus: burst.length,
			iterations: 1,
			startTime: `${plan.duration_s + 5}s`,
			maxDuration: '30s'
		}
	},
	// Sub-metrics per scenario only exist when a threshold names them.
	thresholds: {
		'http_req_duration{scenario:steady}': ['p(99)<250'],
		'http_req_duration{scenario:burst}': ['p(99)<2000'],
		'http_req_failed{scenario:steady}': ['rate<0.001'],
		'http_req_failed{scenario:burst}': ['rate<0.001'],
		'http_reqs{scenario:steady}': ['count>0'],
		'http_reqs{scenario:burst}': ['count>0'],
		'dropped_iterations{scenario:steady}': ['count<1000000'],
		'allowed_ms{scenario:steady}': ['p(99)<1000']
	}
};

// A payment that's denied is still a good answer: 201 with the decision.
const ok = (r) => r.status === 201 || r.status === 200;

function send(req) {
	return {
		method: 'POST',
		url: GATEWAY + req.path,
		body: req.body,
		params: { headers: req.headers, tags: { name: 'POST /v1/intents' } }
	};
}

export function steadyPay() {
	const i = exec.scenario.iterationInTest;
	if (i >= steady.length) return; // the plan ran out: never resend a signed request
	const req = send(steady[i]);
	const r = http.request(req.method, req.url, req.body, req.params);
	check(r, { 'answered': ok });
	timeAllowed(r);
}

function timeAllowed(r) {
	if (!ok(r)) return;
	try {
		const d = r.json('decision');
		if (d && d.verdict === 'allow') allowedMs.add(r.timings.duration, { scenario: exec.scenario.name });
	} catch (_) {
		// not JSON: already counted as a failed check
	}
}

export function burstPay() {
	const mine = burst[(exec.vu.idInTest - 1) % burst.length]; // one burst agent per VU
	const rs = http.batch(mine.map((q) => {
		const s = send(q);
		return [s.method, s.url, s.body, s.params];
	}));
	for (const r of rs) {
		check(r, { 'answered': ok });
		timeAllowed(r);
	}
}

const val = (m, k) => (m && m.values && m.values[k] !== undefined ? m.values[k] : 0);

export function handleSummary(data) {
	const group = (name) => {
		const reqs = data.metrics[`http_reqs{scenario:${name}}`];
		const dur = data.metrics[`http_req_duration{scenario:${name}}`];
		const failed = data.metrics[`http_req_failed{scenario:${name}}`];
		const dropped = data.metrics[`dropped_iterations{scenario:${name}}`];
		return {
			requests: val(reqs, 'count'),
			rate: name === 'steady' ? val(reqs, 'count') / plan.duration_s : 0, // a burst has no rate
			failed: val(failed, 'passes'),
			dropped: val(dropped, 'count'),
			p50_ms: val(dur, 'med'),
			p95_ms: val(dur, 'p(95)'),
			p99_ms: val(dur, 'p(99)'),
			max_ms: val(dur, 'max'),
			allowed_p50_ms: val(data.metrics[`allowed_ms{scenario:${name}}`], 'med'),
			allowed_p99_ms: val(data.metrics[`allowed_ms{scenario:${name}}`], 'p(99)')
		};
	};
	const out = { k6_version: __ENV.K6_VERSION || '', groups: { steady: group('steady'), burst: group('burst') } };
	return {
		[`${RUN}/k6.json`]: JSON.stringify(out, null, 2),
		stdout: `steady ${JSON.stringify(out.groups.steady)}\nburst ${JSON.stringify(out.groups.burst)}\n`
	};
}
