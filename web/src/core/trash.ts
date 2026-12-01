import { ApiError } from "./api";
import { nameProblem } from "./names";
import { Store } from "./store";
import type { TrashItem } from "./trash-api";
import { moveTarget, parent } from "./tree";
import { message } from "./workspace";

export interface TrashState {
  /** Newest first; undefined until loaded. */
  items?: TrashItem[] | undefined;
  /** The trash holds more than the server lists. */
  truncated?: boolean | undefined;
  error?: string | undefined;
  /** What the last delete for good did, for a screen reader; cleared by the next request. */
  status?: string | undefined;
}

export interface TrashDeps {
  list(): Promise<{ items: TrashItem[]; truncated: boolean }>;
  restore(id: string, folder: string, name: string): Promise<string>;
  /** Removes the item for good (ADR-0049). */
  purge(id: string): Promise<void>;
  /** Removes every item for good: how many went, and how many something else was moving. */
  empty(): Promise<{ purged: number; busy: number }>;
  /** The tree: reload the folder that holds path, and show path. */
  changed(path: string): Promise<void>;
  reveal(path: string): Promise<void>;
}

/**
 * Where a typed path puts a restored item: empty means the vault root under its own name, a
 * trailing slash a folder under its own name ("ops/"), anything else a folder and a new name.
 * A note keeps its extension when the new name has none, as in a move.
 */
export function restoreTarget(typed: string, name: string, kind: "file" | "folder"): { folder: string; name: string } {
  const t = typed.trim();
  const to = moveTarget(name, t === "" || t.endsWith("/") ? `${t}${name}` : t, kind);
  const folder = parent(to);
  return { folder, name: folder === "" ? to : to.slice(folder.length + 1) };
}

/**
 * Items can be deleted for good only from a trash with records (ADR-0049), whose list says
 * when each item goes (removesAt); the MVP's trash has neither.
 */
export function canPurge(items: TrashItem[] | undefined): boolean {
  return items?.some((i) => i.removesAt !== undefined) ?? false;
}

const hour = 3_600_000;
const day = 24 * hour;

/**
 * When the purge removes an item, as the list shows it: "removed for good in 6 days". It
 * rounds down, so the item never goes sooner than it says; the purge runs within the hour
 * after removesAt. Empty when the item has no removesAt.
 */
export function removesIn(removesAt: string | undefined, now: number): string {
  const at = removesAt === undefined ? NaN : Date.parse(removesAt);
  if (Number.isNaN(at)) return "";
  const left = at - now;
  if (left < hour) return "removed for good within the hour";
  if (left < 2 * day) {
    const h = Math.floor(left / hour);
    return `removed for good in ${h} ${h === 1 ? "hour" : "hours"}`;
  }
  return `removed for good in ${Math.floor(left / day)} days`;
}

/** The question Empty trash asks: how many items go, and that it can't be undone. */
export function emptyQuestion(listed: number, truncated: boolean): string {
  const what = truncated ? `all the items in the trash, more than the ${listed} listed,` : listed === 1 ? "the 1 item in the trash" : `all ${listed} items in the trash`;
  return `Delete ${what} forever? This can't be undone.`;
}

/** The trash (ADR-0024): what is in it, restoring an item, and deleting items for good (ADR-0049). */
export class Trash {
  readonly state = new Store<TrashState>({});

  constructor(private readonly deps: TrashDeps) {}

  async load(): Promise<void> {
    try {
      const { items, truncated } = await this.deps.list();
      this.state.update((s) => ({ ...s, items, truncated, error: undefined }));
    } catch (err) {
      this.state.update((s) => ({ ...s, error: `Couldn't list the trash: ${message(err)}` }));
    }
  }

  /** Restores item to the typed path (see restoreTarget); returns its new path, or undefined (the state says why). */
  async restore(item: TrashItem, typed: string): Promise<string | undefined> {
    const to = restoreTarget(typed, item.name, item.kind);
    // A note's name follows the same rule as for New note and Rename (names.ts).
    const problem = item.kind === "file" ? nameProblem(to.name) : undefined;
    if (problem) {
      this.state.update((s) => ({ ...s, error: `Couldn't restore ${item.name}: ${problem}`, status: undefined }));
      return undefined;
    }
    this.clear();
    let path: string;
    try {
      path = await this.deps.restore(item.id, to.folder, to.name);
    } catch (err) {
      // Read the list again whatever the failure: the item may be gone (410, restored or
      // removed elsewhere), or restored although the answer was an error (ADR-0024).
      await this.load();
      this.state.update((s) => ({ ...s, error: `Couldn't restore ${item.name}: ${restoreError(err, to, this.gone(item))}` }));
      return undefined;
    }
    this.state.update((s) => ({ ...s, items: s.items?.filter((i) => i.id !== item.id), error: undefined }));
    await this.deps.changed(path);
    await this.deps.reveal(path);
    return path;
  }

  /** Deletes item for good; true once it is gone (the state says why not). */
  async purge(item: TrashItem): Promise<boolean> {
    this.clear();
    try {
      await this.deps.purge(item.id);
    } catch (err) {
      // As for a restore: the list says what is still there (a 410's item is gone already).
      await this.load();
      this.state.update((s) => ({ ...s, error: `Couldn't delete ${item.name} forever: ${purgeError(err, this.gone(item))}` }));
      return false;
    }
    this.state.update((s) => ({ ...s, items: s.items?.filter((i) => i.id !== item.id), status: `Deleted ${item.name} forever.` }));
    return true;
  }

  /**
   * Deletes every item for good, then reads the list again: an item something else was
   * moving (busy) stays if it was being restored, and the alert says how many there were.
   */
  async empty(): Promise<void> {
    this.clear();
    let done: { purged: number; busy: number };
    try {
      done = await this.deps.empty();
    } catch (err) {
      // It may have stopped part way: the list shows what is left.
      await this.load();
      this.state.update((s) => ({ ...s, error: `Couldn't empty the trash: ${purgeError(err, false)}` }));
      return;
    }
    await this.load();
    const { purged, busy } = done;
    this.state.update((s) => ({
      ...s,
      status: `Deleted ${purged} ${purged === 1 ? "item" : "items"} forever.`,
      error:
        busy === 0
          ? s.error
          : `${busy} ${busy === 1 ? "item was" : "items were"} being moved into or out of the trash, so ${busy === 1 ? "it wasn't" : "they weren't"} deleted. If ${busy === 1 ? "it's" : "they're"} still listed in a moment, try again.`,
    }));
  }

  /**
   * Clears the last error and status before a request, so the same message after a retry is
   * a new alert that a screen reader announces again.
   */
  private clear(): void {
    this.state.update((s) => ({ ...s, error: undefined, status: undefined }));
  }

  /** The list, just read again, no longer has item. */
  private gone(item: TrashItem): boolean {
    return !(this.state.value.items?.some((i) => i.id === item.id) ?? false);
  }
}

const busyNow = "it's being moved into or out of the trash right now. If it's still listed in a moment, try again.";
const notThere = "it's no longer in the trash.";

function busyElsewhere(err: unknown): boolean {
  return err instanceof ApiError && err.status === 409 && err.code === "trash-busy";
}

function restoreError(err: unknown, to: { folder: string; name: string }, gone: boolean): string {
  if (busyElsewhere(err)) {
    // The purge, or an unfinished restore or delete, holds the item (ADR-0048): another name
    // wouldn't help, and the list was just read again, so it shows whether the item is there.
    return gone ? notThere : busyNow;
  }
  if (err instanceof ApiError && err.status === 409) {
    return `${to.folder === "" ? "the vault" : to.folder} already has something named ${to.name}. Type another name.`;
  }
  return message(err);
}

function purgeError(err: unknown, gone: boolean): string {
  if (busyElsewhere(err)) return gone ? notThere : busyNow;
  // The API module words every 503 as a busy server; a read-only vault (ADR-0037) lasts
  // until an administrator restarts it, so waiting a moment wouldn't help.
  if (err instanceof ApiError && err.status === 503 && err.code === "read-only") {
    return "the server is read-only after a storage error. Nothing can be deleted until an administrator fixes it and restarts the server.";
  }
  return message(err);
}
