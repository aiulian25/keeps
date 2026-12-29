import { useId, useState, type FormEvent } from "react";
import { accountApi } from "../../api/endpoints";
import { ApiError } from "../../api/client";
import { Button } from "../../components/Button";
import { Dialog } from "../../components/Dialog";
import { FormError, PasswordField } from "../../components/form/Field";
import { COMMON } from "../../constants/copy";
import { AUTHENTICATOR_COPY, REAUTH_COPY } from "./copy";
import {
  errorMessage,
  fieldErrors,
  isReauthenticationRequired,
} from "./errors";
import {
  EMPTY_SECOND_FACTOR,
  SecondFactorField,
  secondFactorBody,
} from "./SecondFactorField";

interface Props {
  verified: boolean;
  onConfirm: (proof: ReturnType<typeof secondFactorBody>) => Promise<void>;
  onClose: () => void;
}

export function DisableAuthenticatorDialog({
  verified,
  onConfirm,
  onClose,
}: Props) {
  const formId = useId();
  const [confirmed, setConfirmed] = useState(verified);
  const [factor, setFactor] = useState(EMPTY_SECOND_FACTOR);
  const [needsPassword, setNeedsPassword] = useState(false);
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);

  const submit = async (event: FormEvent) => {
    event.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const proof = secondFactorBody(factor);
      if (needsPassword) {
        await accountApi.reauthenticate({
          password,
          ...proof,
          forTotpDisable: true,
        });
        setConfirmed(true);
        setNeedsPassword(false);
        setPassword("");
        setFactor(EMPTY_SECOND_FACTOR);
      }
      await onConfirm(confirmed || needsPassword ? {} : proof);
      onClose();
    } catch (caught) {
      if (isReauthenticationRequired(caught)) {
        setNeedsPassword(true);
        setConfirmed(false);
      } else if (caught instanceof ApiError && caught.code === "invalid_code") {
        setConfirmed(false);
      }
      setError(caught);
    } finally {
      setBusy(false);
    }
  };

  const fields = fieldErrors(error);
  return (
    <Dialog
      open
      title={AUTHENTICATOR_COPY.turnOffTitle}
      onClose={onClose}
      footer={
        <>
          <Button onClick={onClose}>{COMMON.cancel}</Button>
          <Button type="submit" form={formId} variant="danger" busy={busy}>
            {AUTHENTICATOR_COPY.turnOff}
          </Button>
        </>
      }
    >
      <form id={formId} className="stack" onSubmit={submit}>
        <p className="muted">{AUTHENTICATOR_COPY.turnOffText}</p>
        <FormError message={fields.code ? "" : errorMessage(error)} />
        {needsPassword && (
          <PasswordField
            label={REAUTH_COPY.password}
            autoComplete="current-password"
            value={password}
            onValueChange={setPassword}
            required
            autoFocus
          />
        )}
        {!confirmed && (
          <SecondFactorField
            value={factor}
            onChange={setFactor}
            error={fields.code}
          />
        )}
      </form>
    </Dialog>
  );
}
