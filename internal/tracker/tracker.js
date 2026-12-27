((document) => {
  var script = document.currentScript;
  var data = script.dataset;
  if (!data.site || navigator.webdriver ||
      data.allowLocalhost == null && // data-allow-localhost may be empty
      /(^|\.)localhost$|^127\.|^\[::1\]$/.test(location.hostname)) {
    return;
  }

  var supermetry = window.supermetry ||= {};
  /*@core*/
  if (data.consent == "required" || data.beforeSend || supermetry.beforeSend ||
      [data.manual, data.forms, data.outbound, data.downloads].includes("true")) {
    try {
      supermetry._q = [];
      for (let method of ["pageview", "track", "identify", "consent", "optIn", "optOut"]) {
        supermetry[method] = (...args) => supermetry._q.push(() => supermetry[method](...args));
      }
      // A clone of the executing script inherits its already-started flag.
      let replacement = document.createElement("script");
      Object.assign(replacement.dataset, data);
      replacement.nonce = script.nonce;
      // Put full first even when the original URL already has a query or fragment.
      replacement.src = script.src.replace(/\?|(?=#|$)/, "?full=1&");
      document.head.appendChild(replacement);
    } catch (_) {}
    return;
  }
  /*@end*/

  /*@full*/
  var manual = data.manual == "true";
  /*@end*/
  var lastLocation;
  var ignored;
  try { ignored = localStorage.supermetry_ignore; } catch (_) {}
  /*@full*/ var pageURL; /*@end*/
  // A hidden page starts at zero. Only null means engagement was already sent.
  var started, maxScroll;
  var profileID;

  function permitted() {
    return !ignored && !navigator.globalPrivacyControl && navigator.doNotTrack != "1" && window.doNotTrack != "1" /*@full*/ && !denied && !paused /*@end*/;
  }
  function key(url) {
    return data.hash == "true" ? url : url.split("#")[0];
  }
  /*@full*/
  function run(payload) {
    var hook = supermetry.beforeSend || window[data.beforeSend];
    var result;
    if (typeof hook != "function") return payload;
    try {
      result = hook({
        name: payload.name,
        url: payload.url,
        referrer: payload.referrer,
        props: payload.props,
        engagement_ms: payload.engagement_ms,
        scroll_pct: payload.scroll_pct
      });
    } catch (error) {
      return;
    }
    if (!result || typeof result != "object") return;
    ["name", "url", "referrer", "props", "engagement_ms", "scroll_pct"].forEach((field) => {
      if (field in result) payload[field] = result[field];
    });
    return payload;
  }
  var gated = data.consent == "required";
  var paused = gated ? [] : 0;
  var denied;
  function emit(payload) {
    if (denied) return;
    if (paused) {
      if (paused.length == 20) {
        var drop = paused.findIndex((event) => event.name != "pageview");
        paused.splice(drop < 0 ? 0 : drop, 1);
      }
      paused.push(payload);
      return;
    }
    payload = run(payload);
    if (payload) post(payload);
  }
  /*@end*/

  function send(name, props, engagement, scroll, revenue, traits) {
    var payload = {
      v: 1,
      ts: Date.now(),
      id: (crypto.randomUUID?.() || Math.random().toString(16)).replace(/\W/g, ""),
      site: data.site,
      name: name,
      url: /*@full*/ pageURL || /*@end*/ lastLocation,
      referrer: document.referrer,
      screen_width: screen.width,
      props: props || {},
      engagement_ms: engagement || 0,
      scroll_pct: scroll || 0,
      revenue: revenue,
      profile_id: profileID,
      traits: traits
    };
    /*@full*/
    emit(payload);
  }
  function post(payload) {
    /*@end*/
    // fetch(keepalive) survives page exit like sendBeacon, but blockers file
    // it as a regular request instead of a "ping", which lists block
    // wholesale. no-cors with a string body keeps it a simple request (no
    // preflight) that follows redirects without CORS headers, as beacons do.
    if (permitted()) fetch(data.api || "/api/public/v1/events", {
      method: "POST",
      body: JSON.stringify(payload),
      keepalive: true,
      mode: "no-cors"
    }).catch(() => 0);
  }

  function flushEngagement() {
    /*@full*/
    if (!lastLocation) return;
    /*@end*/
    if (started != null) {
      updateScroll();
      send("engagement", 0, started && Date.now() - started, maxScroll);
      started = null;
      maxScroll = 0;
    }
  }

  function updateScroll() {
    var height = Math.max(document.documentElement.scrollHeight, document.body?.scrollHeight || 0);
    if (height) {
      maxScroll = Math.max(maxScroll, Math.min(100,
        Math.round(100 * (scrollY + innerHeight) / height)));
    }
  }

  function startPage(/*@full*/url, props/*@end*/) {
    /*@full*/
    if (lastLocation) {
      supermetry._nav.forEach((hook) => hook());
      flushEngagement();
    }
    /*@end*/
    lastLocation = location.href;
    /*@full*/ supermetry._url = pageURL = url || lastLocation; /*@end*/
    maxScroll = 0;
    started = document.hidden ? 0 : Date.now();
    send("pageview"/*@full*/, props/*@end*/);
  }

  function navigate() {
    if (/*@full*/ manual || /*@end*/ key(location.href) == key(lastLocation)) return;
    /*@core*/ flushEngagement(); /*@end*/
    startPage();
  }

  function route(name) {
    var original = history[name];
    history[name] = (...args) => {
      original.apply(history, args);
      navigate();
    };
  }
  route("pushState");
  addEventListener("popstate", navigate);
  /*@full*/
  if (data.hash == "true") addEventListener("hashchange", navigate);
  /*@end*/
  route("replaceState");
  addEventListener("scroll", () => {
    if (!started || document.hidden) return;
    if (Date.now() - started >= 600000) {
      flushEngagement();
      started = Date.now();
    } else updateScroll();
  });
  document.addEventListener("visibilitychange", () =>
    /*@full*/ !lastLocation ? 0 : /*@end*/ document.hidden ?
    flushEngagement() : (started = Date.now()));
  addEventListener("pagehide", flushEngagement);

  /*@full*/
  supermetry._nav = [];
  supermetry._post = post;
  supermetry._allowed = permitted;
  /*@end*/
  // Opt-out is the only thing the tracker ever stores: a flag, no identifier.
  var opt = (value) => () => {
    ignored = value;
    /*@full*/
    if (value) { profileID = undefined; if (paused) paused = []; supermetry._clearHeatmap?.(); }
    /*@end*/
    try { value ? localStorage.supermetry_ignore = 1 : delete localStorage.supermetry_ignore; } catch (_) {}
    /*@full*/
    // Opting in lifts the opt-out and nothing else: consent comes only from consent(),
    // and an opt-out ends the consent that was given before it.
    if (value) supermetry._privacyState &&= undefined;
    supermetry._privacy?.();
    /*@end*/
  };
  supermetry.optOut = opt(1);
  supermetry.optIn = opt(0);
  /*@full*/
  supermetry.pageview = (options) => {
    var url = options?.url;
    try {
      url = url ? new URL(url, location.href).href : location.href;
    } catch (error) {
      return;
    }
    startPage(url, options?.props);
  };
  supermetry.consent = (granted) => {
    denied = !granted;
    if (!granted) { profileID = undefined; supermetry._clearHeatmap?.(); }
    supermetry._privacyState = !!granted;
    if (gated) {
      var queued = paused;
      paused = granted ? 0 : [];
      if (granted && queued) queued.forEach(emit);
    }
    // After the pause has ended: the recorder starts only while events may be sent.
    supermetry._privacy?.();
  };
  /*@end*/
  supermetry.track = (name, props, options) => send(name, props, 0, 0, options?.revenue);
  // Identification is memory-only, so call identify on every page load.
  supermetry.identify = (id, traits = {}) => {
    if (data.profiles == "false" || !permitted()) return;
    if (id === null) {
      return profileID = undefined;
    }
    if (typeof id != "string" || !id || id.length > 128 ||
        !traits || typeof traits != "object" || Array.isArray(traits)) {
      return;
    }
    let count = 0;
    for (let key in traits) {
      if (++count > 20 || !key || key.length > 64 ||
          typeof traits[key] != "string" || traits[key].length > 256) {
        return;
      }
    }
    profileID = id;
    send("identify", 0, 0, 0, undefined, traits);
  };
  /*@full*/ if (manual) pageURL = location.href; else /*@end*/ startPage();
  /*@full*/
  supermetry._q?.forEach(call => call());
  // For a page that kept one of the waiting functions.
  supermetry._q = {push: call => call()};
  /*@end*/
})(document);
