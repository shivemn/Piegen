// The signed-in session, kept in IndexedDB. The key is stored as the
// non-extractable CryptoKey itself, so it survives a reload but can never
// be read back out as bytes.

import type { State } from './pages/state.js';

export interface Stored {
	pages?: State;
	gateway: string;
	userId: string;
	name: string;
	expires?: string;
	key: CryptoKey;
}

const DB = 'piegen';
const STORE = 'session';

function open(): Promise<IDBDatabase> {
	return new Promise((resolve, reject) => {
		const req = indexedDB.open(DB, 1);
		req.onupgradeneeded = () => req.result.createObjectStore(STORE);
		req.onsuccess = () => resolve(req.result);
		req.onerror = () => reject(req.error);
	});
}

async function tx<T>(mode: IDBTransactionMode, run: (s: IDBObjectStore) => IDBRequest): Promise<T> {
	const db = await open();
	try {
		return await new Promise<T>((resolve, reject) => {
			const transaction = db.transaction(STORE, mode);
			const req = run(transaction.objectStore(STORE));
			transaction.oncomplete = () => resolve(req.result as T);
			transaction.onabort = () => reject(transaction.error);
			req.onerror = () => reject(req.error);
		});
	} finally {
		db.close();
	}
}

export const load = () => tx<Stored | undefined>('readonly', (s) => s.get('current'));
export const save = (v: Stored) => tx<void>('readwrite', (s) => s.put(v, 'current'));
// Never resurrect a signed-out session when a checkout returns late.
export async function updateSandbox(record: Stored) {
	const db = await open();
	try {
		await new Promise<void>((resolve, reject) => {
			const transaction = db.transaction(STORE, 'readwrite');
			const store = transaction.objectStore(STORE);
			const req = store.get('current');
			req.onsuccess = () => {
				if (req.result?.userId !== record.userId || !(Date.parse(record.expires ?? '') > Date.now())) transaction.abort();
				else {
					try { store.put(record, 'current'); }
					catch (error) {
						reject(error);
						transaction.abort();
					}
				}
			};
			transaction.oncomplete = () => resolve();
			transaction.onabort = () => reject(new Error('This sandbox is no longer active.'));
		});
	} finally {
		db.close();
	}
}

export const clear = () => tx<void>('readwrite', (s) => s.delete('current'));
