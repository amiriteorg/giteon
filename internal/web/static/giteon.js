// Everything can be read and done without this. It only makes some things quicker.
const all = (selector, root = document) => [...root.querySelectorAll(selector)];

for (const button of all("[data-copy]")) {
  const text = button.textContent;
  button.hidden = !navigator.clipboard;
  button.addEventListener("click", async () => {
    try {
      await navigator.clipboard.writeText(document.getElementById(button.dataset.copy).textContent);
      button.textContent = "Copied";
    } catch {
      button.textContent = "Copy it by hand";
    }
    setTimeout(() => (button.textContent = text), 2000);
  });
}

for (const input of all("[data-find]")) {
  const rows = all(".repositories li"), none = document.querySelector("[data-none]");
  input.parentElement.hidden = false;
  const find = () => {
    const words = input.value.toLowerCase().split(/\s+/);
    for (const row of rows) {
      const text = (row.querySelector("h2").textContent + " " + row.querySelector(".about").textContent).toLowerCase();
      row.hidden = !words.every((word) => text.includes(word));
    }
    none.hidden = rows.some((row) => !row.hidden);
  };
  input.addEventListener("input", find);
  find(); // the browser may have kept what somebody typed
}

// The history on the front page: a click on a track shows its pull request.
const pulls = all(".pulls > li");
if (pulls.length) {
  const show = (number) => {
    for (const pull of pulls) pull.classList.toggle("on", pull.dataset.pull === number);
    for (const track of all(".tracks [data-pull]")) track.classList.toggle("on", track.dataset.pull === number);
  };
  for (const track of all(".tracks [data-pull]")) track.addEventListener("click", () => show(track.dataset.pull));
  for (const [i, pull] of pulls.entries()) {
    const step = pull.querySelector(".step");
    step.hidden = false;
    for (const button of step.children) {
      const next = pulls[i + Number(button.dataset.step)];
      button.disabled = !next;
      button.addEventListener("click", () => {
        show(next.dataset.pull);
        const same = next.querySelector(`[data-step="${button.dataset.step}"]`);
        (same.disabled ? same.parentElement.querySelector("button:enabled") : same).focus();
      });
    }
  }
}

// The open work of a repository: a track and its row light up together, and a click on a track leads to the row.
for (const track of all(".tracks [data-track]")) {
  const row = document.querySelector(`.work [data-track="${track.dataset.track}"]`);
  const both = all(`[data-track="${track.dataset.track}"]`);
  const light = (on) => both.forEach((one) => one.classList.toggle("on", on));
  for (const one of [track, row]) {
    one.addEventListener("pointerenter", () => light(true));
    one.addEventListener("pointerleave", () => light(false));
  }
  row.addEventListener("focusin", () => light(true));
  row.addEventListener("focusout", () => light(false));
  track.addEventListener("click", () => {
    row.scrollIntoView({ block: "center" });
    row.querySelector("a")?.focus({ preventScroll: true });
  });
}
