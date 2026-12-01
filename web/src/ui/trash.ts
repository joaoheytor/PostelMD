import { html, nothing, type PropertyValues } from "lit";
import { canPurge, emptyQuestion, removesIn, Trash } from "../core/trash";
import { emptyTrash, listTrash, purgeTrashed, restoreTrashed, type TrashItem } from "../core/trash-api";
import type { Workspace } from "../core/workspace";
import { fields, LightElement, openNote, StoreController } from "./base";

/** What a confirmation asks to delete for good: one item, or the whole trash. */
type Confirming = TrashItem | "all";

/**
 * The trash (ADR-0024): what was deleted, newest first, and restoring an item. Restore asks
 * where to put it (the vault root under its own name by default) and never overwrites: a
 * name clash says so, and the field stays open for another name. After a restore the
 * dialog closes and the tree shows the item; a note opens. The owner renders it to open it.
 *
 * A trash with records (ADR-0049) also deletes an item, or all of them, for good. Each asks
 * first, in the dialog, with the focus on Cancel. When an item leaves the list the focus goes
 * to the next item's Restore button, or Close when none is left; never to the page.
 */
export class TrashDialog extends LightElement {
  static override properties = {
    workspace: { attribute: false },
    onClose: { attribute: false },
    restoring: { state: true },
    confirming: { state: true },
    busy: { state: true },
  };
  declare workspace: Workspace;
  declare onClose: () => void;
  /** The item whose restore form is open. */
  declare restoring: TrashItem | undefined;
  /** What the open confirmation would delete for good. */
  declare confirming: Confirming | undefined;
  declare busy: boolean;

  /** Where the item the form or confirmation is about was listed: the focus's place if it goes. */
  private at = 0;
  private trash: Trash | undefined;
  private readonly st = new StoreController(this, () => this.trash?.state);

  constructor() {
    super();
    this.busy = false;
  }

  override connectedCallback(): void {
    const tree = this.workspace.tree;
    this.trash = new Trash({
      list: listTrash,
      restore: restoreTrashed,
      purge: purgeTrashed,
      empty: emptyTrash,
      changed: (p) => tree.changed(p),
      reveal: (p) => tree.reveal(p),
    });
    super.connectedCallback(); // after: the store controller subscribes to this trash
  }

  protected override firstUpdated(): void {
    this.querySelector("dialog")?.showModal();
    void this.trash?.load();
  }

  protected override updated(changed: PropertyValues<this>): void {
    if (!changed.has("restoring") && !changed.has("confirming")) return;
    if (this.confirming) return this.querySelector<HTMLElement>("[data-trash-cancel]")?.focus();
    if (this.restoring) return this.focusField();
    // A form or confirmation closed (Escape, Cancel or done): the focus goes back to the
    // button that opened it, or, when that is gone with its item, to where the item was.
    const was = changed.has("confirming") ? changed.get("confirming") : changed.get("restoring");
    const opener =
      was === "all"
        ? this.querySelector<HTMLElement>("[data-trash-empty]")
        : this.button(changed.has("confirming") ? "trashPurge" : "trashId", was?.id);
    (opener ?? this.next())?.focus();
  }

  private button(key: "trashId" | "trashPurge", id: string | undefined): HTMLElement | undefined {
    return [...this.querySelectorAll<HTMLElement>(key === "trashId" ? "[data-trash-id]" : "[data-trash-purge]")].find((b) => b.dataset[key] === id);
  }

  /** The Restore button of the item now listed where the gone one was, or Close. */
  private next(): HTMLElement | null {
    const restores = this.querySelectorAll<HTMLElement>("[data-trash-id]");
    return restores[Math.min(this.at, restores.length - 1)] ?? this.querySelector<HTMLElement>("[data-trash-close]");
  }

  private focusField(): void {
    const input = this.querySelector<HTMLInputElement>("form.pm-trash-restore input");
    input?.focus();
    input?.select();
  }

  private close = () => this.querySelector("dialog")?.close();

  /** Opens item's restore form, or its or the whole trash's confirmation; closes any other. */
  private open(what: { restoring?: TrashItem; confirming?: Confirming }, item?: TrashItem): void {
    this.at = item ? (this.trash?.state.value.items?.findIndex((i) => i.id === item.id) ?? 0) : 0;
    this.restoring = what.restoring;
    this.confirming = what.confirming;
  }

  private async submit(e: SubmitEvent, item: TrashItem): Promise<void> {
    e.preventDefault();
    if (!this.trash || this.busy) return;
    this.busy = true;
    let path: string | undefined;
    try {
      path = await this.trash.restore(item, fields(e.target as HTMLFormElement)["to"] ?? "");
    } finally {
      this.busy = false;
    }
    if (path === undefined) {
      if (this.trash.state.value.items?.some((i) => i.id === item.id)) this.focusField(); // type another name
      else this.restoring = undefined;
      return;
    }
    this.close();
    if (item.kind === "file") await openNote(this.workspace, path);
  }

  private async purge(what: Confirming): Promise<void> {
    if (!this.trash || this.busy) return;
    this.busy = true;
    try {
      if (what === "all") await this.trash.empty();
      else await this.trash.purge(what);
    } finally {
      this.busy = false;
    }
    this.confirming = undefined;
  }

  /** Escape closes a form or confirmation, not the dialog. */
  private escape = (e: KeyboardEvent) => {
    if (e.key !== "Escape") return;
    e.preventDefault();
    this.restoring = undefined;
    this.confirming = undefined;
  };

  private form(item: TrashItem) {
    return html`<form class="pm-move pm-trash-restore" @submit=${(e: SubmitEvent) => this.submit(e, item)}>
      <label
        >Restore ${item.name} to
        <input name="to" .value=${item.name} spellcheck="false" aria-describedby="pm-trash-hint" @keydown=${this.escape} />
      </label>
      <p id="pm-trash-hint">A path in the vault. A folder ending in / keeps the name: <code>ops/</code>.</p>
      <button type="submit" ?disabled=${this.busy}>Restore</button>
      <button type="button" @click=${() => (this.restoring = undefined)}>Cancel</button>
    </form>`;
  }

  private confirm(what: Confirming, question: string, label: string) {
    return html`<div class="pm-trash-confirm" role="group" aria-labelledby="pm-trash-question" @keydown=${this.escape}>
      <p id="pm-trash-question">${question}</p>
      <button type="button" ?disabled=${this.busy} @click=${() => this.purge(what)}>${label}</button>
      <button type="button" data-trash-cancel @click=${() => (this.confirming = undefined)}>Cancel</button>
    </div>`;
  }

  private item(i: TrashItem, now: number) {
    const removes = removesIn(i.removesAt, now);
    let actions;
    if (this.restoring?.id === i.id) actions = this.form(i);
    else if (this.confirming !== "all" && this.confirming?.id === i.id)
      actions = this.confirm(i, `Delete ${i.name} forever? This can't be undone.`, "Delete forever");
    else
      actions = html`<button type="button" data-trash-id=${i.id} aria-label="Restore ${i.name}" @click=${() => this.open({ restoring: i }, i)}>
          Restore
        </button>
        ${i.removesAt === undefined
          ? nothing
          : html`<button type="button" data-trash-purge=${i.id} aria-label="Delete forever: ${i.name}" @click=${() => this.open({ confirming: i }, i)}>
              Delete forever
            </button>`}`;
    return html`<li>
      <span
        ><strong>${i.name}</strong>${i.kind === "folder" ? " (folder)" : ""}, deleted ${new Date(i.deletedAt).toLocaleString()}${removes
          ? html`<span class="pm-trash-removes">, ${removes}</span>`
          : nothing}</span
      >
      ${actions}
    </li>`;
  }

  private list(items: TrashItem[]) {
    if (items.length === 0) return html`<p>The trash is empty.</p>`;
    const now = Date.now();
    return html`<ul class="pm-draft-list" aria-label="Deleted items">
      ${items.map((i) => this.item(i, now))}
    </ul>`;
  }

  protected override render() {
    const s = this.st.value;
    const emptiable = canPurge(s?.items) && (s?.items?.length ?? 0) > 0;
    return html`<dialog class="pm-dialog" aria-labelledby="pm-trash-title" @close=${() => this.onClose()}>
      <div class="pm-card">
        <h1 id="pm-trash-title">Trash</h1>
        ${s?.error ? html`<p class="pm-error" role="alert">${s.error}</p>` : nothing}
        <p class="pm-trash-status" role="status">${s?.status ?? ""}</p>
        ${s?.items === undefined ? (s?.error ? nothing : html`<p>Loading…</p>`) : this.list(s.items)}
        ${s?.truncated ? html`<p>Showing the newest ${s.items?.length} items.</p>` : nothing}
        ${this.confirming === "all" ? this.confirm("all", emptyQuestion(s?.items?.length ?? 0, s?.truncated ?? false), "Empty trash") : nothing}
        <div class="pm-dialog-actions">
          ${emptiable ? html`<button type="button" data-trash-empty @click=${() => this.open({ confirming: "all" })}>Empty trash</button>` : nothing}
          <button type="button" data-trash-close @click=${this.close}>Close</button>
        </div>
      </div>
    </dialog>`;
  }
}
customElements.define("pm-trash", TrashDialog);
