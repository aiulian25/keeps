import { useEffect, useState } from "react";
import { itemsApi } from "../../api/endpoints";
import type { Group, RoomCosts } from "../../api/types";

// Organise replaces its groups on edits. Items invalidates all room costs
// with the list version, independently of the room metadata request.
type CostSource = Group[] | string;
export function useRoomCosts(enabled: boolean, source: CostSource | null) {
  const [snapshot, setSnapshot] = useState<{
    source: CostSource;
    costs: RoomCosts;
  } | null>(null);
  useEffect(() => {
    if (!enabled || source === null) {
      return;
    }
    let current = true;
    itemsApi.roomCosts().then(
      (loaded) => current && setSnapshot({ source, costs: loaded }),
      () => current && setSnapshot(null),
    );
    return () => {
      current = false;
    };
  }, [enabled, source]);
  return enabled && snapshot?.source === source ? snapshot.costs : null;
}
