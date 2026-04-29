import { useEffect, useLayoutEffect, useState } from "react";
type Appearance = "system" | "light" | "dark";
const key = "rooklet-appearance";
function initial(): Appearance {
  try {
    const saved = localStorage.getItem(key);
    if (saved === "light" || saved === "dark") return saved;
  } catch {
    /* Private browser storage may be unavailable. */
  }
  return "system";
}
export function AppearanceControl() {
  const [preference, setPreference] = useState<Appearance>(initial);
  const [systemDark, setSystemDark] = useState(
    () => matchMedia("(prefers-color-scheme: dark)").matches,
  );
  useEffect(() => {
    const media = matchMedia("(prefers-color-scheme: dark)");
    const change = () => setSystemDark(media.matches);
    media.addEventListener("change", change);
    return () => media.removeEventListener("change", change);
  }, []);
  useLayoutEffect(() => {
    document.documentElement.dataset.theme =
      preference === "system" ? (systemDark ? "dark" : "light") : preference;
  }, [preference, systemDark]);
  function choose(value: Appearance) {
    setPreference(value);
    try {
      localStorage.setItem(key, value);
    } catch {
      /* Appearance remains usable in memory. */
    }
  }
  return (
    <label className="appearance-control">
      <span aria-hidden="true">◐</span>
      <select
        aria-label="Color theme"
        value={preference}
        onChange={(e) => choose(e.target.value as Appearance)}
      >
        <option value="system">System</option>
        <option value="light">Light</option>
        <option value="dark">Dark</option>
      </select>
    </label>
  );
}
