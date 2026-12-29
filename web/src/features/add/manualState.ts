import type { Attachment, ItemInput, PurchaseDate } from "../../api/types";

/** Price paid belongs to an item. Only an existing purchase can be joined. */
export function hasPurchaseId(id: number) {
  return Number.isSafeInteger(id) && id > 0;
}

/**
 * What other screens may hand to the manual form through router state.
 * Home and the import screens pass `url`; item detail passes the purchase
 * fields for "Add another item from this purchase".
 */
export interface ManualItemState {
  url?: string;
  focusInvoice?: boolean;
  purchaseId?: number;
  purchaseCreatedAt?: string;
  purchaseItemName?: string;
  seller?: string;
  orderReference?: string;
  purchaseDate?: PurchaseDate | null;
  fields?: Partial<ItemInput>;
  uploads?: Attachment[];
  mainPhotoToken?: string;
}

/** Router state for the Add item page (Home passes it). */
export interface AddItemState {
  url?: string;
  autoStart?: boolean;
  /** The room open on the Items page: a new item starts in it. */
  room?: string;
}
