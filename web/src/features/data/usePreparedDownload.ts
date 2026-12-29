import { useState } from "react";
import { ApiError } from "../../api/client";
import type { PreparedFile } from "../../api/types";

// A cancelled confirmation or transient error should only repeat the handoff.
export function usePreparedDownload(
  prepare: () => Promise<PreparedFile>,
  download: (file: PreparedFile) => Promise<void>,
  onClose: () => void,
) {
  const [pending, setPending] = useState<PreparedFile | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);

  const close = () => {
    setPending(null);
    setError(null);
    onClose();
  };

  const submit = async () => {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      const file = pending ?? (await prepare());
      setPending(file);
      if (!pending && !file.complete) return;
      await download(file);
      close();
    } catch (caught) {
      if (caught instanceof ApiError && caught.code === "download_expired") {
        setPending(null);
      }
      setError(caught);
    } finally {
      setBusy(false);
    }
  };

  return { pending, busy, error, close, submit };
}
