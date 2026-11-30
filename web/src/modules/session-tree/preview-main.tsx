import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { SessionTreeWorkspace } from "./SessionTreeWorkspace";

const q = new URLSearchParams(window.location.search);
const mode = q.get("mode") === "hub" ? "hub" : "demo";

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <SessionTreeWorkspace defaultMode={mode} />
  </StrictMode>,
);
