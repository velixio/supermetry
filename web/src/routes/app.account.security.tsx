import { createFileRoute } from "@tanstack/react-router";
import { useSSOOutcome } from "@/features/auth/sso";
import { parseSSOSearch } from "@/features/auth/ssoSearch";
import { AccountSecurityPage } from "@/features/settings/AccountSecurityPage";
import { useMe } from "./app.$org";

export const Route = createFileRoute("/app/account/security")({ validateSearch: parseSSOSearch, component: AccountSecurityRoute });

function AccountSecurityRoute() {
  const me = useMe();
  const navigate = Route.useNavigate();
  const outcome = useSSOOutcome(Route.useSearch(), () => void navigate({ search: {}, replace: true }));
  return me.data ? <AccountSecurityPage totpEnabled={Boolean(me.data.user.totp_enabled)} sso={outcome} /> : null;
}
