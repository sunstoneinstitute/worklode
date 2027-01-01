// The Copy button of the login code page. It is hidden until this runs, so
// with scripts off nobody meets a button that does nothing.
(function () {
  var btn = document.querySelector("[data-copy]");
  var status = document.querySelector("[role=status]");
  var code = document.getElementById(btn.getAttribute("data-copy"));
  var timer;

  function say(label) {
    btn.textContent = label;
    status.textContent = label;
    clearTimeout(timer);
    timer = setTimeout(function () {
      btn.textContent = "Copy";
      status.textContent = "";
    }, 1500);
  }

  // The clipboard API is missing on plain http, where a self-hosted server
  // often runs. The older command works there, and leaves the code selected.
  function fallback() {
    var range = document.createRange();
    range.selectNodeContents(code);
    var sel = window.getSelection();
    sel.removeAllRanges();
    sel.addRange(range);
    say(document.execCommand("copy") ? "Copied" : "Selected");
  }

  btn.addEventListener("click", function () {
    if (!navigator.clipboard) return fallback();
    navigator.clipboard.writeText(code.textContent).then(function () { say("Copied"); }, fallback);
  });
  btn.hidden = false;
})();
