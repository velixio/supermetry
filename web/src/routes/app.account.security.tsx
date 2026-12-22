import { createFileRoute } from "@tanstack/react-router";
import { AccountSecurityPage } from "@/features/settings/AccountSecurityPage";
import { useMe } from "./app.$org";

export const Route = createFileRoute("/app/account/security")({ component: AccountSecurityRoute });

function AccountSecurityRoute() {
  const me = useMe();
  return me.data ? <AccountSecurityPage totpEnabled={Boolean(me.data.user.totp_enabled)} /> : null;
}
