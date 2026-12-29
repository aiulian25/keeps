import { useState } from "react";
import { itemsApi } from "../../api/endpoints";
import { Button } from "../../components/Button";
import { FormError } from "../../components/form/Field";
import { errorMessage } from "../attachments/useDocuments";
import { TRASH_COPY } from "./copy";

export function RestoreNotice({
  id,
  reload,
}: {
  id: number;
  reload: () => Promise<unknown>;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const restore = async () => {
    setBusy(true);
    setError("");
    try {
      await itemsApi.restore(id);
      if (!(await reload())) setError(TRASH_COPY.refresh);
    } catch (caught) {
      setError(errorMessage(caught));
    } finally {
      setBusy(false);
    }
  };
  return (
    <section className="stack">
      <p>{TRASH_COPY.readOnly}</p>
      <div>
        <Button variant="primary" busy={busy} onClick={restore}>
          {TRASH_COPY.restore}
        </Button>
      </div>
      <FormError message={error} />
    </section>
  );
}
