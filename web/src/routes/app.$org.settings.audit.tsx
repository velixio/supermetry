import { createFileRoute } from "@tanstack/react-router";
import { AuditPage } from "@/features/settings/SettingsPages";
import { useOrganization } from "@/features/settings/routeContext";

export const Route = createFileRoute("/app/$org/settings/audit")({
  component: AuditRoute,
});
function AuditRoute() {
  const { org } = Route.useParams();
  const membership = useOrganization(org);
  return membership ? <AuditPage orgId={membership.org.id} orgName={membership.org.name} sites={membership.sites} /> : null;
}
