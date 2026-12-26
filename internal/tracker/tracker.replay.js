(() => {
  var script = document.currentScript, data = script.dataset;
  var api = window.supermetry;
  // Only these two values record. Everything else, also "never" on the tag of a page, means no.
  if (!api || !/^(auto|always)$/.test(data.replay)) return;
  // The last answer given to consent(), or whether the page needs one.
  function granted() {
    return api._privacyState ?? (data.replay == "auto" && data.consent != "required");
  }
  function start() {
    var connection = navigator.connection;
    if (!granted() || !api._allowed() || api._replay || connection?.saveData || /^(slow-)?2g$/.test(connection?.effectiveType)) return;
    // Replay lives next to the events endpoint: keep a first-party proxy's
    // path prefix (/sm/api/public/v1/events -> /sm). A custom event path has
    // no known suffix, so it falls back to the origin.
    var events = new URL(data.api || "/api/public/v1/events", location.href);
    var prefix = events.pathname.match(/^(.*)\/api\/public\/v1\/events\/?$/);
    var base = events.origin + (prefix ? prefix[1] : "");
    // The site's neutral events path (<base>/e/<site>) carries the recorder
    // and its uploads under the same base, away from "replay" URLs.
    var path = events.pathname.replace(/\/$/, "");
    var neutral = path.endsWith("/e/" + data.site) ? events.origin + path : "";
    api._replay = {s: data.site, o: base, p: neutral};
    var replayScript = document.createElement("script");
    // Browsers keep a recorder for a day. The number is new when the recorder has changed.
    replayScript.src = (neutral ? neutral + "/r.js" : base + "/replay.js") + "?3";
    document.head.appendChild(replayScript);
  }
  api.replay = {trigger: (reason) => api._replayTrigger = reason || "manual"};
  api._privacy = () => {
    api._replayConsent = api._privacyState;
    api._replayDenied = !granted();
    if (granted() && api._allowed()) start();
    else api._replayStop?.();
  };
  api._privacy();
})();
