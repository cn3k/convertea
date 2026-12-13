import { useState, useRef, useCallback, useEffect } from "react";
import {
  createJob,
  deleteJob,
  downloadUrl,
  getFormats,
  getJob,
  type FormatMap,
} from "../api";

// how often we ask the backend "are we there yet" while a job runs.
// lower = snappier progress bar, higher = fewer requests
const POLL_MS = 1000;

// just for the "supported conversions" card at the bottom, purely visual.
// formats that exist in the backend but aren't listed here land in "Other" automatically
const CATEGORY_GROUPS: { label: string; exts: string[] }[] = [
  { label: "Video", exts: ["mp4", "webm", "avi", "mov", "mkv", "gif"] },
  { label: "Audio", exts: ["mp3", "wav", "ogg", "flac", "aac", "m4a"] },
  { label: "Image", exts: ["png", "jpg", "jpeg", "webp", "bmp", "tiff", "svg", "heic"] },
];

function formatBytes(bytes: number): string {
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(0)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

function getExtension(filename: string): string {
  return filename.split(".").pop()?.toLowerCase() ?? "";
}

// one state machine for the whole flow, easier to follow than a bunch of booleans
type ConvertState =
  | { type: "idle" }
  | { type: "uploading" } // file is on its way to the server
  | { type: "converting"; progress: number } // 0 = we don't know yet
  | { type: "done"; jobId: string; filename: string; size: number }
  | { type: "error"; message: string };

interface Props {
  // from /api/config, undefined until it loads (then we just skip the size check)
  maxUploadMB?: number;
}

export default function Converter({ maxUploadMB }: Props) {
  const [formats, setFormats] = useState<FormatMap | null>(null);
  const [formatsError, setFormatsError] = useState<string | null>(null);
  const [file, setFile] = useState<File | null>(null);
  const [targetFormat, setTargetFormat] = useState<string>("");
  const [dragOver, setDragOver] = useState(false);
  const [state, setState] = useState<ConvertState>({ type: "idle" });

  const inputRef = useRef<HTMLInputElement>(null);
  const pollTimer = useRef<number | null>(null); // the pending setTimeout, so we can cancel it
  const activeJobId = useRef<string | null>(null); // so "new" can tell the server to clean up

  // what can turn into what comes from the backend, never hardcode it here
  useEffect(() => {
    getFormats()
      .then(setFormats)
      .catch((err) => setFormatsError(err instanceof Error ? err.message : "could not load formats"));
  }, []);

  const stopPolling = () => {
    if (pollTimer.current !== null) {
      window.clearTimeout(pollTimer.current);
      pollTimer.current = null;
    }
  };

  // leaving the page mid-conversion? stop pinging the server
  useEffect(() => stopPolling, []);

  const allExtensions = formats ? Object.keys(formats) : [];
  const fileExt = file ? getExtension(file.name) : "";
  const supportedOutputs = formats && fileExt ? (formats[fileExt] ?? []) : [];
  const busy = state.type === "uploading" || state.type === "converting";

  const handleFile = useCallback(
    (f: File) => {
      const ext = getExtension(f.name);
      if (!allExtensions.includes(ext)) {
        setState({ type: "error", message: `Unsupported file type: .${ext}` });
        return;
      }
      // the server checks this too, this is just so people don't wait for a doomed upload
      if (maxUploadMB && f.size > maxUploadMB * 1024 * 1024) {
        setState({ type: "error", message: `File is too big (max ${maxUploadMB} MB)` });
        return;
      }
      setFile(f);
      setTargetFormat("");
      setState({ type: "idle" });
    },
    [formats, maxUploadMB]
  );

  const handleDrop = (e: React.DragEvent) => {
    e.preventDefault();
    setDragOver(false);
    const f = e.dataTransfer.files[0];
    if (f) handleFile(f);
  };

  const handleInputChange = (e: React.ChangeEvent<HTMLInputElement>) => {
    const f = e.target.files?.[0];
    if (f) handleFile(f);
  };

  // asks the backend how the job is doing, then schedules itself again until it's over
  const poll = (id: string) => {
    pollTimer.current = window.setTimeout(async () => {
      try {
        const job = await getJob(id);

        if (job.status === "done") {
          setState({
            type: "done",
            jobId: id,
            filename: job.filename ?? "converted file",
            size: job.size ?? 0,
          });
        } else if (job.status === "failed") {
          setState({ type: "error", message: job.error ?? "Conversion failed" });
        } else {
          // queued or running. queued has no progress yet so we show 0
          setState({ type: "converting", progress: job.status === "running" ? job.progress : 0 });
          poll(id);
        }
      } catch (err) {
        setState({ type: "error", message: err instanceof Error ? err.message : "Conversion failed" });
      }
    }, POLL_MS);
  };

  const handleConvert = async () => {
    if (!file || !targetFormat) return;
    setState({ type: "uploading" });

    try {
      const { id } = await createJob(file, targetFormat);
      activeJobId.current = id;
      setState({ type: "converting", progress: 0 });
      poll(id);
    } catch (err) {
      setState({ type: "error", message: err instanceof Error ? err.message : "Conversion failed" });
    }
  };

  const handleReset = () => {
    stopPolling();

    // be nice to the server and let it delete the files now instead of waiting for the ttl.
    // if it fails who cares, the cleanup job gets it eventually
    if (activeJobId.current) {
      deleteJob(activeJobId.current).catch(() => {});
      activeJobId.current = null;
    }

    setFile(null);
    setTargetFormat("");
    setState({ type: "idle" });
    if (inputRef.current) inputRef.current.value = "";
  };

  // extra group for formats the backend knows but CATEGORY_GROUPS doesn't
  const groupedExts = new Set(CATEGORY_GROUPS.flatMap((g) => g.exts));
  const otherExts = allExtensions.filter((e) => !groupedExts.has(e));
  const groups = otherExts.length
    ? [...CATEGORY_GROUPS, { label: "Other", exts: otherExts }]
    : CATEGORY_GROUPS;

  // can't do anything without the format list, so say what's up instead of a blank card
  if (!formats) {
    return (
      <div className="card">
        <div className="card-title">upload a file</div>
        {formatsError ? (
          <div className="status-box error">✗ Can't reach the backend: {formatsError}</div>
        ) : (
          <div className="status-box loading">
            <span className="spinner" /> Loading…
          </div>
        )}
      </div>
    );
  }

  return (
    <div>
      <div className="card">
        <div className="card-title">upload a file</div>

        {/* dropzone, shown until a file is picked */}
        {!file && (
          <div
            className={`upload-zone ${dragOver ? "drag-over" : ""}`}
            onDragOver={(e) => { e.preventDefault(); setDragOver(true); }}
            onDragLeave={() => setDragOver(false)}
            onDrop={handleDrop}
            onClick={() => inputRef.current?.click()}
          >
            <span className="upload-icon">↑</span>
            <div className="upload-label">Drop a file or click to browse</div>
            <div className="upload-hint">
              Video · Audio · Image{maxUploadMB ? ` — max ${maxUploadMB}MB` : ""}
            </div>
            <input
              ref={inputRef}
              type="file"
              // only offer file types the backend can actually handle
              accept={allExtensions.map((e) => `.${e}`).join(",")}
              onChange={handleInputChange}
              style={{ display: "none" }}
            />
          </div>
        )}

        {/* file picked: show it + the output format chips */}
        {file && (
          <>
            <div className="file-info">
              <span className="file-ext">.{fileExt}</span>
              <span className="file-name">{file.name}</span>
              <span className="file-size">{formatBytes(file.size)}</span>
              <button
                className="btn btn-ghost"
                onClick={handleReset}
                disabled={state.type === "uploading"}
                style={{ padding: "4px 8px", fontSize: "0.8rem" }}
              >
                ✕
              </button>
            </div>

            {/* the chips are whatever /api/formats says this extension can become */}
            {supportedOutputs.length > 0 && (
              <div className="format-select-area">
                <div className="format-select-label">convert to</div>
                <div className="format-grid">
                  {supportedOutputs.map((fmt) => (
                    <button
                      key={fmt}
                      className={`format-chip ${targetFormat === fmt ? "selected" : ""}`}
                      onClick={() => setTargetFormat(fmt)}
                      disabled={busy}
                    >
                      .{fmt}
                    </button>
                  ))}
                </div>
              </div>
            )}

            <div className="convert-actions">
              <button
                className="btn btn-primary"
                onClick={handleConvert}
                disabled={!targetFormat || busy}
              >
                {busy ? (
                  <><span className="spinner" /> Converting…</>
                ) : (
                  <>⟳ Convert</>
                )}
              </button>
              {!targetFormat && !busy && (
                <span style={{ fontSize: "0.78rem", fontFamily: "var(--font-mono)", color: "var(--text-dim)" }}>
                  ← pick a format first
                </span>
              )}
            </div>

            {/* progress. uploading has no percentage (fetch can't report upload progress),
                so it gets the shimmer. same while the backend hasn't reported anything yet */}
            {busy && (
              <div className="status-box loading" style={{ marginTop: 16 }}>
                <span className="spinner" />
                <div style={{ flex: 1 }}>
                  <div style={{ marginBottom: 8 }}>
                    {state.type === "uploading"
                      ? "Uploading…"
                      : `Converting ${fileExt} → ${targetFormat}…`}
                  </div>
                  <div className="progress-bar">
                    {state.type === "converting" && state.progress > 0 ? (
                      <div className="progress-fill" style={{ width: `${state.progress}%` }} />
                    ) : (
                      <div className="progress-fill indeterminate" />
                    )}
                  </div>
                </div>
              </div>
            )}

            {state.type === "error" && (
              <div className="status-box error" style={{ marginTop: 16 }}>
                ✗ {state.message}
              </div>
            )}

            {/* done: the save button is a plain link, the browser handles the download */}
            {state.type === "done" && (
              <div className="status-box success" style={{ marginTop: 16 }}>
                <div className="result-card">
                  <div className="result-info">
                    <div className="result-filename">✓ {state.filename}</div>
                    <div className="result-size">{formatBytes(state.size)}</div>
                  </div>
                  <div style={{ display: "flex", gap: 8 }}>
                    <a
                      href={downloadUrl(state.jobId)}
                      download={state.filename}
                      className="btn-download"
                    >
                      ↓ Save file
                    </a>
                    <button
                      className="btn btn-secondary"
                      style={{ padding: "12px 16px", fontSize: "0.82rem" }}
                      onClick={handleReset}
                    >
                      New
                    </button>
                  </div>
                </div>
              </div>
            )}
          </>
        )}

        {/* errors before a file is picked (wrong type, too big) */}
        {!file && state.type === "error" && (
          <div className="status-box error" style={{ marginTop: 16 }}>
            ✗ {state.message}
          </div>
        )}
      </div>

      {/* supported conversions, built from the same /api/formats data */}
      <div className="card" style={{ padding: "24px 32px" }}>
        <div className="formats-title">supported conversions</div>
        <div className="conversions-grid">
          {groups.map(({ label, exts }) => (
            <div key={label}>
              <div
                style={{
                  fontSize: "0.68rem",
                  fontFamily: "var(--font-mono)",
                  color: "var(--accent)",
                  textTransform: "uppercase",
                  letterSpacing: "0.1em",
                  marginBottom: 10,
                  opacity: 0.8,
                }}
              >
                {label}
              </div>
              <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
                {exts.filter((e) => formats[e]).map((ext) => (
                  <div key={ext} className="format-row">
                    <span className="from">.{ext}</span>
                    <span className="arrow">→</span>
                    {/* only the first 3 targets to keep the rows short */}
                    <span className="to">
                      {formats[ext].slice(0, 3).map((f) => `.${f}`).join(" ")}
                      {formats[ext].length > 3 ? "…" : ""}
                    </span>
                  </div>
                ))}
              </div>
            </div>
          ))}
        </div>
      </div>
    </div>
  );
}
