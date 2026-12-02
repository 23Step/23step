package viewer

// DashboardInlineScript powers the shared Usage Dashboard page (/app/dashboard):
// localizing <time class="localtime"> timestamps, auto-submitting filter selects,
// and switching the Activity & Token Trend chart between Tokens, Sessions, Runs,
// and Duration modes.
const DashboardInlineScript = `<script>(function(){
  var times = document.querySelectorAll("time.localtime");
  for (var t = 0; t < times.length; t++) {
    var when = new Date(times[t].getAttribute("datetime"));
    if (!isNaN(when.getTime())) {
      times[t].textContent = when.toLocaleString(undefined, {day:"numeric", month:"short", year:"numeric", hour:"2-digit", minute:"2-digit"});
    }
  }
  var selects = document.querySelectorAll("select[data-autosubmit]");
  for (var i = 0; i < selects.length; i++) {
    selects[i].addEventListener("change", function () {
      if (!this.form) return;
      var targetScope = this.getAttribute("data-autosubmit");
      var scopeInput = this.form.querySelector('input[name="scope"]');
      if (targetScope && targetScope !== "1" && scopeInput) {
        scopeInput.value = targetScope;
      }
      if (typeof this.form.requestSubmit === "function") this.form.requestSubmit();
      else this.form.submit();
    });
  }
  var chartRoot = document.querySelector("[data-trend-chart]");
  if (chartRoot) {
    var modeBtns = chartRoot.querySelectorAll("[data-chart-mode]");
    function setMode(mode) {
      chartRoot.setAttribute("data-active-mode", mode);
      for (var b = 0; b < modeBtns.length; b++) {
        var on = modeBtns[b].getAttribute("data-chart-mode") === mode;
        modeBtns[b].classList.toggle("is-on", on);
        modeBtns[b].setAttribute("aria-pressed", on ? "true" : "false");
      }
    }
    for (var m = 0; m < modeBtns.length; m++) {
      modeBtns[m].addEventListener("click", function () {
        setMode(this.getAttribute("data-chart-mode") || "tokens");
      });
    }
  }
})();</script>`
