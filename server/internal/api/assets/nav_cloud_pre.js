(function () {
  function isShortPluginDocPath(pathname) {
    if (!pathname || pathname.length < 4 || pathname.charAt(0) !== "/" || pathname.charAt(2) !== "/") return false;
    if ("cleadtwgrnf".indexOf(pathname.charAt(1)) < 0) return false;
    var id = pathname.slice(3);
    if (!id || id.indexOf("/") >= 0) return false;
    var low = id.toLowerCase();
    if (low.slice(-5) === ".json" || low.slice(-3) === ".md") return false;
    return true;
  }
  function isPluginWorkspaceSoftNavPath(pathname) {
    if (pathname === "/app/plugins") return true;
    if (isShortPluginDocPath(pathname)) return true;
    if (!pathname || pathname.indexOf("/app/marketplace/") !== 0) return false;
    var rest = pathname.slice("/app/marketplace/".length);
    if (!rest || rest === "catalog") return false;
    var parts = rest.split("/");
    if (parts[0] === "plugins") return false;
    if (parts.length === 1) return parts[0].length > 0;
    if (parts.length === 2) {
      if (!parts[0] || !parts[1]) return false;
      var seg = parts[1].toLowerCase();
      if (seg === "rollup.md" || seg.slice(-3) === ".md" || seg.slice(-5) === ".json") return false;
      return true;
    }
    return false;
  }
  function isMarketplaceSoftNavPath(pathname) {
    if (pathname === "/app/marketplace" || pathname === "/app/marketplace/catalog") return true;
    return isPluginWorkspaceSoftNavPath(pathname);
  }
  window.__step23CloudNav = {
    enablePluginsTab: true,
    enableMutedTab: true,
    pluginsTabTitle: "Plugins \u2014 View live and completed Session Marketplace plugin runs (LastLook, Aegis, Polygraph, Attest, ADR, Stride, DebtRadar, SchemaWatch, GuideCraft, ShipLog, TechRadar, TestForge, Skilled)",
    pluginPathPrefix: "/app/marketplace/",
    billingUrl: "/app/billing",
    settingsHref: "/app/settings#live-overlay-settings",
    pluginsEmptyText: "No plugin activity right now. LastLook, Aegis, Attest, ADR, Stride, SchemaWatch, TestForge, and ShipLog runs appear here.",
    skipInlineScript: function (code) {
      return code.indexOf("smartlook") >= 0;
    },
    pluginPurpose: {
      lastlook: "One last look before merge — merge verdict, triaged diffs, risk findings, and visual proof",
      lore: "Drafts concise, illustrative Architecture Decision Records on demand (context, diagram, rejected options, trade-offs)",
      adr: "Drafts concise, illustrative Architecture Decision Records on demand (context, diagram, rejected options, trade-offs)",
      stride: "Scores session execution efficiency (0\u2013100), spots retry loops & file churn, and generates AGENTS.md rules",
      debtradar: "Scans reasoning traces and diffs for silent workarounds, weakened tests, and hidden pre-merge shortcuts",
      polygraph: "Independently audits sessions for silent sabotage, say-vs-do contradictions, ML/eval tampering, and sandbagging loops",
      aegis: "Audits application security, secret leaks, and attack surface across OWASP ASVS & ISO 27001:2022",
      attest: "Evaluates SOC 2 Type II, GDPR, ISO 27001:2022 & OWASP ASVS compliance controls and PII boundaries",
      schemawatch: "Flags breaking API routes, wire schema changes, unsafe SQL migrations, and env/CLI config drift",
      guidecraft: "Converts verified browser and app sessions into annotated step-by-step product guides",
      shiplog: "Drafts customer changelogs, sales & support demo guides, and technical upgrade notes",
      techradar: "Sweeps session languages, frameworks, tools, and migrations onto your living company technology sonar",
      testforge: "Synthesizes runnable Playwright & Cypress E2E specs plus unit and failure-grounded regression tests",
      skilled: "Distills one or more completed sessions on demand into a reusable SKILL.md skill with harness install guides"
    },
    pluginMeta: {
      lastlook: { name: "LastLook", icon: "\u2726", unit: "lastlook", verb: "Running" },
      aegis: { name: "Aegis", icon: "\ud83d\udee1", unit: "scan", verb: "Scanning" },
      attest: { name: "Attest", icon: "\u2713", unit: "attestation", verb: "Auditing" },
      lore: { name: "ADR", icon: "\u2696", unit: "record", verb: "Drafting" },
      adr: { name: "ADR", icon: "\u2696", unit: "record", verb: "Drafting" },
      stride: { name: "Stride", icon: "\u26a1", unit: "audit", verb: "Auditing" },
      schemawatch: { name: "SchemaWatch", icon: "\u25c7", unit: "check", verb: "Checking" },
      testforge: { name: "TestForge", icon: "\ud83e\uddea", unit: "suite", verb: "Forging" },
      debtradar: { name: "DebtRadar", icon: "\ud83d\udce1", unit: "scan", verb: "Scanning" },
      polygraph: { name: "Polygraph", icon: "\ud83d\udcc8", unit: "audit", verb: "Auditing" },
      guidecraft: { name: "GuideCraft", icon: "\ud83d\udcd6", unit: "guide", verb: "Crafting" },
      shiplog: { name: "ShipLog", icon: "\ud83d\ude80", unit: "release", verb: "Drafting" },
      skilled: { name: "Skilled", icon: "\ud83d\udee0", unit: "skill", verb: "Distilling" }
    },
    isExtraSoftNavPath: function (p) {
      if (p === "/app/dashboard" || p === "/app/brain" || p === "/app/settings" || p === "/app/account" || p === "/app/organization" || p === "/app/billing" || p === "/app/keys/new" || p === "/app/admin") return true;
      return isMarketplaceSoftNavPath(p);
    },
    isExtraRedirectPath: function (p) {
      return p === "/app/onboarding";
    },
    isExtraDynamicPath: function (p) {
      return p === "/app/dashboard" || isMarketplaceSoftNavPath(p);
    },
    activeNavHref: function (p) {
      if (p === "/app/dashboard" || p === "/app") return "/app/dashboard";
      if (p === "/app/brain") return "/app/brain";
      if (isPluginWorkspaceSoftNavPath(p)) return "/app/plugins";
      return "";
    },
    pageLoadLabel: function (p) {
      if (!p || p === "/app" || p === "/app/dashboard") return "Loading Dashboard\u2026";
      if (p === "/app/brain") return "Loading Team Brain\u2026";
      if (p === "/app/plugins") return "Loading Plugins\u2026";
      if (p === "/app/marketplace" || p === "/app/marketplace/catalog") return "Loading Marketplace\u2026";
      if (p.indexOf("/app/marketplace/lastlook") === 0 || p.indexOf("/c/") === 0) return "Loading LastLook\u2026";
      if (p.indexOf("/app/marketplace/adr") === 0 || p.indexOf("/app/marketplace/lore") === 0 || p.indexOf("/l/") === 0) return "Loading ADR\u2026";
      if (p.indexOf("/app/marketplace/stride") === 0 || p.indexOf("/t/") === 0) return "Loading Stride\u2026";
      if (p.indexOf("/app/marketplace/aegis") === 0 || p.indexOf("/e/") === 0) return "Loading Aegis\u2026";
      if (p.indexOf("/app/marketplace/attest") === 0 || p.indexOf("/a/") === 0) return "Loading Attest\u2026";
      if (p.indexOf("/app/marketplace/debtradar") === 0 || p.indexOf("/d/") === 0) return "Loading DebtRadar\u2026";
      if (p.indexOf("/app/marketplace/polygraph") === 0 || p.indexOf("/p/") === 0) return "Loading Polygraph\u2026";
      if (p.indexOf("/app/marketplace/guidecraft") === 0 || p.indexOf("/g/") === 0) return "Loading GuideCraft\u2026";
      if (p.indexOf("/app/marketplace/techradar") === 0 || p.indexOf("/n/") === 0) return "Loading TechRadar\u2026";
      if (p.indexOf("/app/marketplace/schemawatch") === 0 || p.indexOf("/w/") === 0) return "Loading SchemaWatch\u2026";
      if (p.indexOf("/app/marketplace/testforge") === 0 || p.indexOf("/f/") === 0) return "Loading TestForge\u2026";
      if (p.indexOf("/app/marketplace/shiplog") === 0 || p.indexOf("/r/") === 0) return "Loading ShipLog\u2026";
      if (p.indexOf("/app/marketplace/skilled") === 0 || p.indexOf("/k/") === 0) return "Loading Skilled\u2026";
      if (p.indexOf("/app/marketplace/codestamp") === 0) return "Loading CodeStamp\u2026";
      if (p.indexOf("/app/marketplace/") === 0) return "Loading Plugin\u2026";
      if (p === "/app/settings" || p === "/app/onboarding") return "Loading Settings\u2026";
      if (p === "/app/account") return "Loading Account\u2026";
      if (p === "/app/organization") return "Loading Organization\u2026";
      if (p === "/app/billing") return "Loading Billing\u2026";
      if (p === "/app/keys/new") return "Loading API Keys\u2026";
      if (p === "/app/admin") return "Loading Admin\u2026";
      if (p === "/auth/logout") return "Signing out\u2026";
      return "";
    }
  };
})();
