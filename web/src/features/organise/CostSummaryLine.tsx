import { useEffect, useState } from "react";
import { itemsApi } from "../../api/endpoints";
import { Button } from "../../components/Button";
import { COMMON } from "../../constants/copy";
import type { Group, RoomCosts } from "../../api/types";
import { COST_COPY } from "./copy";
import { formatCosts, formatTotals } from "./costs";
import styles from "./Organise.module.css";

// Match the room breakdown's refresh cycle without making either request
// depend on the other. A failed request must not look like an empty home.
export function HomeTotal({ groups }: { groups: Group[] }) {
  const [attempt, setAttempt] = useState(0);
  const [result, setResult] = useState<{
    groups: Group[];
    total: string | null;
  }>();
  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    itemsApi.totals(signal).then(
      (totals) => {
        if (!signal.aborted) setResult({ groups, total: formatTotals(totals) });
      },
      () => {
        if (!signal.aborted) setResult({ groups, total: null });
      },
    );
    return () => controller.abort();
  }, [groups, attempt]);

  if (result?.groups !== groups) return null;
  if (result.total === null)
    return (
      <span role="status">
        {COST_COPY.unavailable}{" "}
        <Button
          compact
          onClick={() => {
            setResult(undefined);
            setAttempt((value) => value + 1);
          }}
        >
          {COMMON.retry}
        </Button>
      </span>
    );
  return (
    <span>
      {COST_COPY.wholeHome}{" "}
      <strong className={styles.cost}>
        {result.total || COST_COPY.noPrices}
      </strong>
    </span>
  );
}

/** "All rooms £1,352 · Not in a room £9.50 · 2 items without a price" */
export function CostSummaryLine({ costs }: { costs: RoomCosts }) {
  const allRooms = formatCosts(costs.allRooms);
  const notInRoom = formatCosts(costs.unassigned);
  const unpriced =
    costs.allRooms.unpricedItems + costs.unassigned.unpricedItems;
  return (
    <p className={styles.costSummary} aria-label={COST_COPY.summaryLabel}>
      <span>
        {COST_COPY.allRooms}{" "}
        <strong className={styles.cost}>
          {allRooms || COST_COPY.noPrices}
        </strong>
      </span>
      {notInRoom && (
        <span className="muted">
          {COST_COPY.notInRoom} <span className={styles.cost}>{notInRoom}</span>
        </span>
      )}
      {unpriced > 0 && (
        <span className="muted">{COST_COPY.withoutPrice(unpriced)}</span>
      )}
    </p>
  );
}
