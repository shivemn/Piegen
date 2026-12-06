import { describe, expect, it } from 'vitest';
import { follow, parse, type StreamEvent } from './sse.js';

function body(chunks: string[]): ReadableStream<Uint8Array> {
	const enc = new TextEncoder();
	return new ReadableStream({
		start(c) {
			for (const ch of chunks) c.enqueue(enc.encode(ch));
			c.close();
		}
	});
}

describe('parse', () => {
	it('reads events split anywhere across chunks', async () => {
		const out: StreamEvent[] = [];
		for await (const e of parse(body(['retry: 2000\n: ready\n\nid: 7\nev', 'ent: piegen.intent.decided\ndata: {"a":', '1,\ndata: "b":2}\n\n: keep-alive\n\nid: 8\ndata: x\n\n'])))
			out.push(e);
		expect(out).toEqual([
			{ id: '7', event: 'piegen.intent.decided', data: '{"a":1,\n"b":2}' },
			{ id: '8', event: 'message', data: 'x' }
		]);
	});
});

describe('follow', () => {
	it('reconnects with the last event id', async () => {
		const asked: string[] = [];
		const ac = new AbortController();
		const got: string[] = [];
		let n = 0;
		const open = async (last: string) => {
			asked.push(last);
			n++;
			if (n === 1) return new Response(body(['id: 1\ndata: a\n\n']));
			if (n === 2) return new Response(body(['id: 2\ndata: b\n\n']));
			ac.abort();
			return new Response(body([]));
		};
		const statuses: string[] = [];
		const origSetTimeout = globalThis.setTimeout;
		// no real waiting between reconnects in the test
		(globalThis as any).setTimeout = (fn: () => void) => origSetTimeout(fn, 0);
		try {
			await follow(open, (e) => got.push(e.data), (s) => statuses.push(s), ac.signal);
		} finally {
			globalThis.setTimeout = origSetTimeout;
		}
		expect(got).toEqual(['a', 'b']);
		expect(asked).toEqual(['', '1', '2']);
		expect(statuses[0]).toBe('connecting');
		expect(statuses).toContain('live');
		expect(statuses.at(-1)).toBe('stopped');
	});
});
