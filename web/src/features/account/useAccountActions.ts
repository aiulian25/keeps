import { accountApi } from "../../api/endpoints";
import type { Account, PasskeySummary } from "../../api/types";
import { useSession } from "../../session/SessionContext";
import { createPasskey } from "../../session/webauthn";
import { useReauthenticated } from "./ReauthProvider";

type AccountChanges = Partial<
  Pick<Account, "displayName" | "householdName" | "currency">
>;

/** Every account and security change, with reauthentication handled. */
export function useAccountActions() {
  const { account, replaceAccount, refresh } = useSession();
  const { withReauthentication } = useReauthenticated();

  // Adopt the new CSRF value before the one-time codes are displayed.
  // Refresh can fail after the browser has already accepted the new cookie.
  const rotateFactorSession = (enabled: boolean) => (csrfToken: string) => {
    if (account) {
      replaceAccount({
        ...account,
        csrfToken,
        totpEnabled: enabled,
        totpDisableVerified: false,
        recoveryCodesRemaining: enabled ? account.recoveryCodesRemaining : 0,
      });
    }
  };

  return {
    update: async (changes: AccountChanges) =>
      replaceAccount(await accountApi.update(changes)),

    /** The server rotates this session and ends the others; pick up the new one. */
    changePassword: async (
      body: Parameters<typeof accountApi.changePassword>[0],
    ) => {
      await accountApi.changePassword(body);
      await refresh();
    },

    addPasskey: async (name: string) => {
      const start = await withReauthentication(() => accountApi.passkeyBegin());
      const credential = await createPasskey(start.options);
      // A confirmation deadline can pass during the browser prompt. Only
      // retry finish, with the same in-memory response to the same challenge.
      const registration = { challengeId: start.challengeId, name, credential };
      replaceAccount(
        await withReauthentication(() =>
          accountApi.passkeyFinish(registration),
        ),
      );
    },
    renamePasskey: async (passkey: PasskeySummary, name: string) =>
      replaceAccount(
        await withReauthentication(() =>
          accountApi.passkeyRename(passkey, name),
        ),
      ),
    removePasskey: async (passkey: PasskeySummary) =>
      replaceAccount(
        await withReauthentication(() => accountApi.passkeyRemove(passkey)),
      ),

    beginAuthenticator: () =>
      withReauthentication(() => accountApi.totpBegin()),
    confirmAuthenticator: (code: string) =>
      withReauthentication(() =>
        accountApi.totpConfirm(code, rotateFactorSession(true)),
      ),
    turnOffAuthenticator: async (
      proof: Parameters<typeof accountApi.totpDisable>[0],
    ) => {
      await accountApi.totpDisable(proof, rotateFactorSession(false));
    },
    newRecoveryCodes: () =>
      withReauthentication(() =>
        accountApi.recoveryCodes(rotateFactorSession(true)),
      ),
  };
}
