import { useCallback } from "react";
import { ApiError, EDIT_CONFLICT_CODE } from "../../api/client";
import { itemsApi } from "../../api/endpoints";
import type { Item, ItemSummary } from "../../api/types";
import { useToast } from "../../components/Toast";
import { COMMON } from "../../constants/copy";
import { inputFromItem } from "./itemInput";
import { ITEMS_COPY } from "./itemsCopy";

interface Move {
  /** The item exactly as the move saved it, with its new revision. */
  moved: Item;
  /** The room the move replaced, as the server had it. */
  previousRoom: string;
}

// Saves the item as it is now with only its room changed. The revision check
// still refuses the save if the item was edited somewhere else in between.
async function moveToRoom(itemId: number, room: string): Promise<Move> {
  const current = await itemsApi.get(itemId);
  const moved = await itemsApi.update(itemId, current.revision, {
    ...inputFromItem(current),
    room,
  });
  return { moved, previousRoom: current.room?.name ?? "" };
}

// Undo belongs to one move: it saves from the item exactly as that move left
// it, so a later move or edit makes the revision check refuse it instead of
// being overwritten.
function undoMove({ moved, previousRoom }: Move) {
  return itemsApi.update(moved.id, moved.revision, {
    ...inputFromItem(moved),
    room: previousRoom,
  });
}

function isEditConflict(error: unknown) {
  return error instanceof ApiError && error.code === EDIT_CONFLICT_CODE;
}

function movedTitle(room: string) {
  if (room === "") {
    return ITEMS_COPY.movedOutOfRoom;
  }
  return ITEMS_COPY.movedTo(room);
}

/** Moves an item to another room ("" for none) and offers Undo in the toast. */
export function useMoveItem() {
  const { notify } = useToast();
  return useCallback(
    async (item: ItemSummary, room: string, onMoved: () => void) => {
      const failed = () =>
        notify({ title: ITEMS_COPY.moveFailed, tone: "error" });
      let move: Move;
      try {
        move = await moveToRoom(item.id, room);
      } catch {
        failed();
        return;
      }
      onMoved();
      const undoFailed = (error: unknown) => {
        if (!isEditConflict(error)) {
          failed();
          return;
        }
        notify({ title: ITEMS_COPY.undoSkipped });
        onMoved();
      };
      notify({
        title: movedTitle(room),
        action: {
          label: COMMON.undo,
          onAction: () => {
            undoMove(move).then(onMoved).catch(undoFailed);
          },
        },
      });
    },
    [notify],
  );
}
