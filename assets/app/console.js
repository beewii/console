// Console-owned behavior the shadcn-templ bundle does not provide. The
// sidebar bundle already binds Ctrl B and stores the sidebar_state cookie.
(function () {
  "use strict";

  // Ctrl K (Cmd K on macOS) opens the search dialog by pressing its trigger,
  // so the dialog keeps the primitive's focus handling.
  document.addEventListener("keydown", (e) => {
    if (!(e.ctrlKey || e.metaKey) || e.altKey || e.key.toLowerCase() !== "k") return;
    const trigger = document.querySelector("[data-console-search-trigger]");
    if (!trigger) return;
    e.preventDefault();
    trigger.click();
  });

  // A selected search result navigates to the page it names.
  document.addEventListener("command-select", (e) => {
    const href = e.target instanceof Element ? e.target.getAttribute("data-href") : null;
    if (href) window.location.assign(href);
  });
})();
