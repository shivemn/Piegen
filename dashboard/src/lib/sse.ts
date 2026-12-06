// Server-Sent Events over fetch, so each connection can be signed like any
// other request (EventSource can't send headers). Reconnects with
// Last-Event-ID, backing off up to 15 s.

export interface StreamEvent {
	id: string;
	event: string;
	data: string;
}

/** Splits an event-stream body into events. */
export async function* parse(body: ReadableStream<Uint8Array>): AsyncGenerator<StreamEvent> {
	const reader = body.getReader();
	const dec = new TextDecoder();
	let buf = '';
	let ev: StreamEvent = { id: '', event: 'message', data: '' };
	let data: string[] = [];
	for (;;) {
		const { value, done } = await reader.read();
		if (done) return;
		buf += dec.decode(value, { stream: true });
		let nl: number;
		while ((nl = buf.indexOf('\n')) >= 0) {
			const line = buf.slice(0, nl).replace(/\r$/, '');
			buf = buf.slice(nl + 1);
			if (line === '') {
				if (data.length) yield { ...ev, data: data.join('\n') };
				ev = { id: ev.id, event: 'message', data: '' };
				data = [];
				continue;
			}
			if (line.startsWith(':')) continue;
			const i = line.indexOf(':');
			const field = i < 0 ? line : line.slice(0, i);
			const val = i < 0 ? '' : line.slice(i + 1).replace(/^ /, '');
			if (field === 'id') ev.id = val;
			else if (field === 'event') ev.event = val;
			else if (field === 'data') data.push(val);
		}
	}
}

export type Status = 'connecting' | 'live' | 'reconnecting' | 'stopped';

/**
 * Keeps a stream open until signal aborts. open() makes one signed request,
 * given the last event id seen ('' at first).
 */
export async function follow(
	open: (lastId: string, signal: AbortSignal) => Promise<Response>,
	onEvent: (e: StreamEvent) => void,
	onStatus: (s: Status, detail?: string) => void,
	signal: AbortSignal
) {
	let last = '';
	let wait = 1000;
	onStatus('connecting');
	while (!signal.aborted) {
		try {
			const resp = await open(last, signal);
			if (!resp.ok || !resp.body) throw new Error(`HTTP ${resp.status}`);
			onStatus('live');
			wait = 1000;
			for await (const e of parse(resp.body)) {
				if (e.id) last = e.id;
				onEvent(e);
			}
		} catch (err) {
			if (signal.aborted) break;
			onStatus('reconnecting', (err as Error).message);
		}
		if (signal.aborted) break;
		onStatus('reconnecting');
		await new Promise((r) => setTimeout(r, wait));
		wait = Math.min(wait * 2, 15_000);
	}
	onStatus('stopped');
}
