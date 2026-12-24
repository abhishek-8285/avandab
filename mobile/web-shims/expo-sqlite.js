// Web shim for expo-sqlite: the web build runs every database on ONE shared
// worker, and its lazy VFS init races when several databases open at once
// ("Invalid VFS state"). Serialize all database calls through a single queue.
// Aliased in metro.config.js for web only; native keeps the real module.
import * as SQLite from 'expo-sqlite/build/index.js';

const databases = new Map();
let queue = Promise.resolve();

function serialize(fn) {
  const run = queue.then(fn, fn);
  // Keep the queue alive after a rejection so one failed call cannot wedge
  // every later database call.
  queue = run.catch(() => {});
  return run;
}

function wrapDatabase(name, db) {
  return new Proxy(db, {
    get(target, prop, receiver) {
      const value = Reflect.get(target, prop, receiver);
      if (typeof value !== 'function') return value;
      return (...args) => serialize(() => value.apply(target, args));
    },
  });
}

export function openDatabaseAsync(name, ...rest) {
  if (!databases.has(name)) {
    databases.set(name, serialize(() => SQLite.openDatabaseAsync(name, ...rest)).then((db) => wrapDatabase(name, db)));
  }
  return databases.get(name);
}

export function openDatabaseSync(name, ...rest) {
  if (!databases.has(name)) {
    databases.set(name, wrapDatabase(name, SQLite.openDatabaseSync(name, ...rest)));
  }
  return databases.get(name);
}

export * from 'expo-sqlite/build/index.js';
