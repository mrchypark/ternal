const portalError = (message) => {
  const alert = document.getElementById("portal-error");
  if (alert) {
    alert.textContent = message;
    alert.hidden = !message;
  }
};
document.addEventListener("htmx:before:request", () => portalError(""));
document.addEventListener("htmx:response:error", () => {
  portalError("Unable to load the requested data. The displayed data may be out of date. Try again or reload the page.");
});
document.addEventListener("htmx:error", () => {
  portalError("Unable to connect. Check your connection and try again.");
});
document.addEventListener("htmx:after:swap", () => {
  document.getElementById("workspace")?.focus({ preventScroll: true });
  connectPortalEvents();
});

let portalEvents = null;
let portalEventsView = "";

function currentPortalView() {
  const params = new URLSearchParams(window.location.search);
  return params.get("view") || "hosts";
}

function connectPortalEvents() {
  if (!document.getElementById("workspace") || typeof EventSource === "undefined") {
    return;
  }
  const view = currentPortalView();
  if (portalEvents && portalEventsView === view) {
    return;
  }
  if (portalEvents) {
    portalEvents.close();
    portalEvents = null;
  }
  portalEventsView = view;
  const source = new EventSource(`/events?view=${encodeURIComponent(view)}`);
  let refreshTimer = null;
  const queueRefresh = () => {
    if (refreshTimer) {
      return;
    }
    refreshTimer = window.setTimeout(() => {
      refreshTimer = null;
      if (source !== portalEvents) {
        return;
      }
      const refreshBtn = document.querySelector(".portal-workspace-actions a[hx-get]");
      if (refreshBtn && typeof window.htmx !== "undefined" && typeof window.htmx.trigger === "function") {
        window.htmx.trigger(refreshBtn, "click");
      }
    }, 250);
  };
  // The stream carries wakeups, not replayable rows. Re-read the authenticated
  // view after a reconnect, even if no new write follows the interruption.
  let connected = false;
  source.addEventListener("ready", () => {
    if (connected) {
      queueRefresh();
    }
    connected = true;
  });
  source.addEventListener("update", queueRefresh);
  portalEvents = source;
}

window.addEventListener("beforeunload", () => {
  if (portalEvents) {
    portalEvents.close();
    portalEvents = null;
  }
});

connectPortalEvents();
