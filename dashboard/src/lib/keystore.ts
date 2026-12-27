// The signed-in session, kept in IndexedDB. The key is stored as the
// non-extractable CryptoKey itself, so it survives a reload but can never
// be read back out as bytes.

export interface Stored {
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
export const clear = () => tx<void>('readwrite', (s) => s.delete('current'));
