import "@testing-library/jest-dom/vitest";

import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { MemberRoleSelect } from "./MemberRoleSelect";
import { TotpQr } from "./TotpQr";
import { TrackingSnippet } from "./TrackingSnippet";

afterEach(cleanup);

describe("settings security boundaries", () => {
  it("hides the owner role from a non-owner editor", () => {
    render(
      <MemberRoleSelect
        actorRole="admin"
        value="viewer"
        onChange={() => undefined}
      />,
    );

    expect(
      screen.queryByRole("option", { name: "Owner" }),
    ).not.toBeInTheDocument();
    expect(screen.getByRole("option", { name: "Admin" })).toBeInTheDocument();
  });

  it("copies a tracking snippet containing the site public ID", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText },
    });
    render(<TrackingSnippet publicId="site_public_42" />);

    fireEvent.click(
      screen.getByRole("button", { name: /copy tracking snippet/i }),
    );

    expect(await screen.findByText(/copied/i)).toBeVisible();
    expect(writeText).toHaveBeenCalledWith(
      expect.stringContaining("site_public_42"),
    );
    expect(writeText).toHaveBeenCalledWith(
      expect.stringContaining("/js/script.full.js"),
    );
  });

  it("switches between the server full and core snippets", () => {
    const view = render(
      <TrackingSnippet
        publicId="site_public_42"
        snippet='<script src="https://stats.example/js/custom.js"></script>'
        fullSnippet='<script src="https://stats.example/js/custom.full.js"></script>'
      />,
    );

    const full = view.getByRole("radio", { name: /full script/i });
    const core = view.getByRole("radio", { name: /core script/i });
    expect(full).toBeChecked();
    expect(full).toHaveAccessibleName(/3\.6 KB \(gzip\)/);
    expect(core).toHaveAccessibleName(/1\.25 KB \(gzip\)/);
    expect(view.getByText(/custom\.full\.js/)).toBeVisible();
    expect(view.getByText(/web vitals/i)).toBeVisible();

    fireEvent.click(core);
    expect(core).toBeChecked();
    expect(view.getByText(/custom\.js/)).toBeVisible();
  });

  it("shows one installation snippet when the server returns the per-site URL", () => {
    const snippet = '<script defer src="https://stats.example/js/abc123def456.js"></script>';
    render(
      <TrackingSnippet
        publicId="abc123def456"
        snippet={snippet}
        fullSnippet={snippet}
      />,
    );

    expect(screen.queryByRole("radio")).not.toBeInTheDocument();
    expect(screen.getByText(/abc123def456\.js/)).toBeVisible();
    expect(screen.getByText(/session replay only starts from this URL/i)).toBeVisible();
    expect(screen.getByText(/script\.full\.js/)).toBeVisible();
  });

  it("renders a TOTP QR locally without a network request", () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch");
    render(
      <TotpQr uri="otpauth://totp/Supermetry:test@example.com?secret=JBSWY3DPEHPK3PXP&issuer=Supermetry" />,
    );

    expect(
      screen.getByRole("img", { name: /authenticator setup qr code/i }),
    ).toBeVisible();
    expect(fetchSpy).not.toHaveBeenCalled();
    fetchSpy.mockRestore();
  });
});
