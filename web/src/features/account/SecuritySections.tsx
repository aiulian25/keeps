import { useEffect, useEffectEvent, useState } from "react";
import { KeyRound, ListOrdered, ShieldCheck } from "lucide-react";
import type { Account, PasskeySummary, TotpSetup } from "../../api/types";
import { OverflowMenu } from "../../components/Bits";
import { Button } from "../../components/Button";
import { useToast } from "../../components/Toast";
import { COMMON } from "../../constants/copy";
import { useSession } from "../../session/SessionContext";
import { passkeysSupported } from "../../session/webauthn";
import { AuthenticatorSetupDialog } from "./AuthenticatorSetupDialog";
import { DisableAuthenticatorDialog } from "./DisableAuthenticatorDialog";
import { ConfirmDialog } from "./ConfirmDialog";
import { TOTAL_RECOVERY_CODES } from "./constants";
import { AUTHENTICATOR_COPY, PASSKEY_COPY, RECOVERY_COPY } from "./copy";
import { errorMessage } from "./errors";
import { formatRelativeTime, formatShortDate } from "./format";
import { NameDialog } from "./NameDialog";
import { RecoveryCodesDialog } from "./RecoveryCodesDialog";
import { SettingsCard, SettingsRow } from "./SettingsRow";
import { useAccountActions } from "./useAccountActions";
import styles from "./Account.module.css";

type PendingConfirmation = "turn-off-authenticator" | "new-codes" | null;

function describePasskeyError(error: unknown) {
  return error instanceof DOMException
    ? PASSKEY_COPY.cancelled
    : errorMessage(error);
}

function passkeyDetails(passkey: PasskeySummary) {
  const used = passkey.lastUsedAt
    ? PASSKEY_COPY.lastUsed(formatRelativeTime(passkey.lastUsedAt))
    : PASSKEY_COPY.neverUsed;
  return `${PASSKEY_COPY.added(formatShortDate(passkey.createdAt))} · ${used}`;
}

/** Passkeys (with their list), authenticator and recovery codes: the Security tab. */
export function SecuritySections({ account }: { account: Account }) {
  const actions = useAccountActions();
  const { refresh, replaceAccount } = useSession();
  const { notify } = useToast();
  const [namingPasskey, setNamingPasskey] = useState(false);
  const [renaming, setRenaming] = useState<PasskeySummary | null>(null);
  const [removing, setRemoving] = useState<PasskeySummary | null>(null);
  const [totpSetup, setTotpSetup] = useState<TotpSetup | null>(null);
  const [recoveryCodes, setRecoveryCodes] = useState<string[] | null>(null);
  const [refreshState, setRefreshState] = useState<
    "idle" | "pending" | "failed"
  >("idle");
  const [pending, setPending] = useState<PendingConfirmation>(null);
  const [startingAuthenticator, setStartingAuthenticator] = useState(false);

  const passkeysUsable = account.passkeysAvailable && passkeysSupported();

  const startAuthenticator = async () => {
    setStartingAuthenticator(true);
    try {
      setTotpSetup(await actions.beginAuthenticator());
    } catch (caught) {
      const message = errorMessage(caught);
      if (message) {
        notify({ title: message, tone: "error" });
      }
    } finally {
      setStartingAuthenticator(false);
    }
  };

  const showRecoveryCodes = (codes: string[]) => {
    setRecoveryCodes(codes);
    setRefreshState("pending");
  };

  const refreshDetails = () => {
    refresh().then(
      () => setRefreshState("idle"),
      () => setRefreshState("failed"),
    );
  };

  // Only a newly displayed set starts this work. Keep the confirmed
  // count in the session even if the follow-up read fails.
  const onCodesIssued = useEffectEvent((count: number) => {
    replaceAccount({
      ...account,
      totpEnabled: true,
      recoveryCodesRemaining: count,
    });
    refreshDetails();
  });
  useEffect(() => {
    if (recoveryCodes) {
      onCodesIssued(recoveryCodes.length);
    }
  }, [recoveryCodes]);

  const refreshNotice = refreshState === "failed" && (
    <div className={styles.inlineActions}>
      <p role="status">
        {account.totpEnabled
          ? RECOVERY_COPY.refreshFailed
          : AUTHENTICATOR_COPY.refreshFailed}
      </p>
      <Button
        compact
        onClick={() => {
          setRefreshState("pending");
          refreshDetails();
        }}
      >
        {RECOVERY_COPY.retryRefresh}
      </Button>
    </div>
  );

  const authenticatorAction = account.totpEnabled ? (
    <Button
      compact
      disabled={refreshState === "pending"}
      onClick={() => setPending("turn-off-authenticator")}
    >
      {AUTHENTICATOR_COPY.turnOff}
    </Button>
  ) : (
    <Button compact busy={startingAuthenticator} onClick={startAuthenticator}>
      {AUTHENTICATOR_COPY.setUp}
    </Button>
  );

  return (
    <>
      <SettingsCard>
        <SettingsRow
          icon={<KeyRound />}
          label={PASSKEY_COPY.title}
          optional
          description={
            passkeysUsable ? PASSKEY_COPY.description : PASSKEY_COPY.unavailable
          }
          action={
            <Button
              compact
              disabled={!passkeysUsable}
              onClick={() => setNamingPasskey(true)}
            >
              {PASSKEY_COPY.setUp}
            </Button>
          }
        >
          <ul className={styles.subList}>
            {account.passkeys.length === 0 && (
              <li className="muted small">{PASSKEY_COPY.none}</li>
            )}
            {account.passkeys.map((passkey) => (
              <li key={passkey.generation} className={styles.subRow}>
                <div className={styles.rowText}>
                  <span>{passkey.name}</span>
                  <span className={styles.rowDescription}>
                    {passkeyDetails(passkey)}
                  </span>
                </div>
                <OverflowMenu
                  label={PASSKEY_COPY.menuLabel(passkey.name)}
                  actions={[
                    {
                      label: COMMON.rename,
                      onSelect: () => setRenaming(passkey),
                    },
                    {
                      label: COMMON.remove,
                      onSelect: () => setRemoving(passkey),
                      tone: "danger",
                    },
                  ]}
                />
              </li>
            ))}
          </ul>
        </SettingsRow>
        <SettingsRow
          icon={<ShieldCheck />}
          label={AUTHENTICATOR_COPY.title}
          optional
          description={AUTHENTICATOR_COPY.description}
          value={account.totpEnabled ? AUTHENTICATOR_COPY.on : undefined}
          action={authenticatorAction}
        />
        <SettingsRow
          icon={<ListOrdered />}
          label={RECOVERY_COPY.title}
          description={
            account.totpEnabled
              ? RECOVERY_COPY.description
              : RECOVERY_COPY.needsAuthenticator
          }
          value={
            account.totpEnabled
              ? RECOVERY_COPY.remaining(
                  account.recoveryCodesRemaining,
                  TOTAL_RECOVERY_CODES,
                )
              : undefined
          }
          action={
            <Button
              compact
              disabled={!account.totpEnabled || refreshState === "pending"}
              onClick={() => setPending("new-codes")}
            >
              {RECOVERY_COPY.newCodes}
            </Button>
          }
        />
      </SettingsCard>

      <NameDialog
        open={namingPasskey}
        title={PASSKEY_COPY.nameTitle}
        label={PASSKEY_COPY.nameLabel}
        hint={PASSKEY_COPY.nameHint}
        initialName={PASSKEY_COPY.defaultName}
        submitLabel={PASSKEY_COPY.continue}
        busyLabel={PASSKEY_COPY.creating}
        describeError={describePasskeyError}
        onSubmit={async (name) => {
          await actions.addPasskey(name);
          notify({ title: PASSKEY_COPY.saved });
        }}
        onClose={() => setNamingPasskey(false)}
      />
      <NameDialog
        open={renaming !== null}
        title={PASSKEY_COPY.renameTitle}
        label={PASSKEY_COPY.nameLabel}
        initialName={renaming?.name ?? ""}
        submitLabel={COMMON.save}
        busyLabel={COMMON.saving}
        onSubmit={async (name) => {
          if (renaming) await actions.renamePasskey(renaming, name);
        }}
        onClose={() => setRenaming(null)}
      />
      <ConfirmDialog
        open={removing !== null}
        title={PASSKEY_COPY.removeTitle(removing?.name ?? "")}
        text={PASSKEY_COPY.removeText}
        confirmLabel={PASSKEY_COPY.remove}
        danger
        onConfirm={async () => {
          if (removing) await actions.removePasskey(removing);
        }}
        onClose={() => setRemoving(null)}
      />
      {pending === "turn-off-authenticator" && (
        <DisableAuthenticatorDialog
          verified={Boolean(account.totpDisableVerified)}
          onConfirm={async (proof) => {
            await actions.turnOffAuthenticator(proof);
            setRefreshState("pending");
            refreshDetails();
            notify({ title: AUTHENTICATOR_COPY.turnedOff });
          }}
          onClose={() => setPending(null)}
        />
      )}
      <ConfirmDialog
        open={pending === "new-codes"}
        title={RECOVERY_COPY.newCodesTitle}
        text={RECOVERY_COPY.newCodesText}
        confirmLabel={RECOVERY_COPY.makeCodes}
        onConfirm={async () => {
          const result = await actions.newRecoveryCodes();
          showRecoveryCodes(result.recoveryCodes);
        }}
        onClose={() => setPending(null)}
      />
      <AuthenticatorSetupDialog
        setup={totpSetup}
        onConfirm={async (code) => {
          const result = await actions.confirmAuthenticator(code);
          setTotpSetup(null);
          showRecoveryCodes(result.recoveryCodes);
        }}
        onClose={() => setTotpSetup(null)}
      />
      {recoveryCodes ? (
        <RecoveryCodesDialog
          codes={recoveryCodes}
          onDone={() => setRecoveryCodes(null)}
        >
          {refreshNotice}
        </RecoveryCodesDialog>
      ) : (
        refreshNotice
      )}
    </>
  );
}
