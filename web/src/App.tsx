import { useEffect, useState } from "react";
import Converter from "./components/Converter";
import { getConfig, type AppConfig } from "./api";
import "./App.css";

export default function App() {
  // server limits (upload size, how long files live). stays null until the backend
  // answers, the ui still works without it, it just hides the numbers
  const [config, setConfig] = useState<AppConfig | null>(null);

  useEffect(() => {
    getConfig().then(setConfig).catch(() => {
      // backend down? the converter shows its own error, no need to shout twice
    });
  }, []);

  return (
    <div className="app">
      <div className="container">
        {/* header: swap the emoji / name / tagline for whatever you like */}
        <header className="header">
          <div className="logo">
            <span className="logo-emoji">🍵</span>
            <span className="logo-text">converTea</span>
          </div>
          <p className="tagline">your files, your server | no ads, no accounts, no subscriptions</p>
        </header>

        <main className="content">
          <Converter maxUploadMB={config?.maxUploadMB} />
        </main>

        {/* footer: the numbers come from the backend env vars (FILE_TTL_MINUTES, MAX_UPLOAD_MB) */}
        <footer className="footer">
          {config && (
            <>
              <span>files auto-delete after {config.fileTTLMinutes} min</span>
              <span className="sep">·</span>
              <span>max {config.maxUploadMB}MB</span>
              <span className="sep">·</span>
            </>
          )}
          {/* forked this? feel free to swap or delete the credit, no hard feelings */}
          <span>built by <a href="https://github.com/cn3k" target="_blank" rel="noreferrer">cn3k</a></span>
        </footer>
      </div>
    </div>
  );
}
