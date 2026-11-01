import React, { useState, useEffect } from "react";
import { createRoot } from "react-dom/client";
import ReactMarkdown from "react-markdown";
import remarkGfm from "remark-gfm";

interface AuditFile {
  filename: string;
  hash: string;
  fullHash: string;
  timestamp: number;
  date: string;
  eventCount?: number;
  groundingCount?: number;
}

interface AuditRoute {
  agent: string;
  when?: string;
  default?: boolean;
  system_prompt: string;
  tools?: string[];
  server_tools?: string[];
}

interface AuditMessage {
  id?: string;
  type: string;
  content?: string;
  system_prompt?: string;
  tools?: string[];
  server_tools?: string[];
  routes?: AuditRoute[];
  function_call?: {
    name: string;
    input: any;
  };
  function_response?: {
    name: string;
    response: string;
  };
  route_selection?: {
    route: string;
    confidence: number;
    reason: string;
    latency_ms: number;
  };
  handoff?: {
    from: string;
    to: string;
    summary: string;
    drop_history?: boolean;
    system_prompt?: string;
    tools?: string[];
    server_tools?: string[];
  };
  grounding?: GroundingMetadata;
  plan?: {
    title: string;
    description: string;
    steps: {
      id: string;
      description: string;
      status: string;
    }[];
  };
  todo?: {
    ID: string;
    Description: string;
    Status: string;
  }[];
}

interface GroundingMetadata {
  tools?: string[];
  web_search_queries?: string[];
  sources?: { title?: string; uri?: string; snippet?: string }[];
  retrieved_urls?: { url: string; status?: string }[];
}

/** Infer server-side tool names for older audits that lack `tools`. */
function resolveGroundingTools(grounding: GroundingMetadata): string[] {
  if (grounding.tools && grounding.tools.length > 0) {
    return grounding.tools;
  }

  const tools: string[] = [];
  const queries = grounding.web_search_queries ?? [];
  const sources = grounding.sources ?? [];
  const retrieved = grounding.retrieved_urls ?? [];

  if (queries.length > 0 || sources.length > 0) {
    // Gemini logs google_search; OpenRouter logs web_search. Prefer the
    // Gemini name when queries are present (Gemini-specific field).
    tools.push(queries.length > 0 ? "google_search" : "web_search");
  }
  if (retrieved.length > 0) {
    tools.push("url_context");
  }

  return tools;
}

// Parsed structure for tool responses
interface ParsedToolResponse {
  type: "structured" | "json" | "text";
  metadata?: Record<string, string>;
  content?: string;
  raw: string;
}

function App() {
  const [audits, setAudits] = useState<AuditFile[]>([]);
  const [selectedAudit, setSelectedAudit] = useState<string | null>(null);
  const [auditContent, setAuditContent] = useState<AuditMessage[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [hideEmpty, setHideEmpty] = useState(true);

  // Load audit files list
  useEffect(() => {
    fetch("/api/audits")
      .then(async (res) => {
        const data = await res.json();
        if (!res.ok) {
          throw new Error(data?.error || `HTTP ${res.status}`);
        }
        return Array.isArray(data) ? data : [];
      })
      .then((data) => setAudits(data))
      .catch((err) => setError(err.message));
  }, []);

  // Load specific audit content
  const loadAudit = async (filename: string) => {
    setLoading(true);
    setError(null);
    setSelectedAudit(filename);

    try {
      const res = await fetch(`/api/audit/${encodeURIComponent(filename)}`);
      const data = await res.json();
      if (!res.ok) {
        throw new Error(data?.error || `HTTP ${res.status}`);
      }
      setAuditContent(Array.isArray(data) ? data : []);
    } catch (err: any) {
      setAuditContent([]);
      setError(err.message);
    } finally {
      setLoading(false);
    }
  };

  const emptyCount = audits.filter(
    (a) => (a.eventCount ?? -1) === 0
  ).length;
  const visibleAudits = hideEmpty
    ? audits.filter((a) => (a.eventCount ?? -1) !== 0)
    : audits;

  return (
    <div className="container">
      <aside className="sidebar">
        <h1>📋 Audits</h1>
        {emptyCount > 0 && (
          <label className="sidebar-toggle">
            <input
              type="checkbox"
              checked={hideEmpty}
              onChange={(e) => setHideEmpty(e.target.checked)}
            />
            Hide empty sessions ({emptyCount})
          </label>
        )}
        <ul className="audit-list">
          {visibleAudits.map((audit) => {
            const isEmpty = (audit.eventCount ?? -1) === 0;
            return (
              <li
                key={audit.filename}
                className={`audit-item ${selectedAudit === audit.filename ? "active" : ""} ${isEmpty ? "empty" : ""}`}
                onClick={() => loadAudit(audit.filename)}
              >
                <div className="audit-hash">{audit.hash}</div>
                <div className="audit-date">
                  {new Date(audit.date).toLocaleString()}
                </div>
                <div className="audit-badges">
                  {audit.eventCount !== undefined && (
                    <span
                      className={`audit-badge events-badge ${isEmpty ? "empty" : ""}`}
                      title={`${audit.eventCount} ${
                        audit.eventCount === 1 ? "event" : "events"
                      }`}
                    >
                      {audit.eventCount} {audit.eventCount === 1 ? "event" : "events"}
                    </span>
                  )}
                  {audit.groundingCount && audit.groundingCount > 0 ? (
                    <span
                      className="audit-badge grounding-badge"
                      title={`${audit.groundingCount} web-tool ${
                        audit.groundingCount === 1 ? "event" : "events"
                      } (google_search / url_context / web_search / web_fetch)`}
                    >
                      <span className="tool-icon">🌐</span>
                      <span>
                        {audit.groundingCount} web
                      </span>
                    </span>
                  ) : null}
                </div>
              </li>
            );
          })}
        </ul>
      </aside>

      <main className="main-content">
        {loading && <div className="loading">Loading...</div>}
        {error && <div className="error">Error: {error}</div>}
        {!selectedAudit && !loading && (
          <div className="empty-state">
            <h2>👈 Select an audit to review</h2>
            <p>Choose an audit from the sidebar to view its contents</p>
          </div>
        )}
        {!loading && selectedAudit && (
          <AuditContent messages={auditContent} />
        )}
      </main>
    </div>
  );
}

function AuditContent({ messages }: { messages: AuditMessage[] }) {
  // A session with only the synthetic User record (system prompt) has no
  // recorded conversation. Surface that explicitly so it doesn't look like a
  // rendering bug.
  const hasEvents = messages.some((m, idx) => idx > 0 || (!m.system_prompt && !m.id));

  return (
    <div>
      {messages.map((msg, idx) => (
        <MessageBlock key={idx} message={msg} index={idx} />
      ))}
      {!hasEvents && messages.length > 0 && (
        <div className="message-block empty-session">
          <div className="message-type">No events recorded</div>
          <div className="message-content">
            This session was registered (system prompt above) but never produced
            any audit events. This typically happens for router agents (which
            log events under their sub-agents' sessions) or for sub-agents that
            were initialized but never invoked.
          </div>
        </div>
      )}
    </div>
  );
}

function ConfiguredToolsSection({
  localTools = [],
  serverTools = [],
}: {
  localTools?: string[];
  serverTools?: string[];
}) {
  if (localTools.length === 0 && serverTools.length === 0) {
    return null;
  }

  return (
    <div className="configured-tools">
      {serverTools.length > 0 && (
        <div className="configured-tool-row">
          <span className="configured-tool-label">Provider tools</span>
          <div className="grounding-tool-badges">
            {serverTools.map((t) => (
              <span key={t} className={`grounding-tool-badge tool-${t}`}>
                {t}
              </span>
            ))}
          </div>
        </div>
      )}
      {localTools.length > 0 && (
        <div className="configured-tool-row">
          <span className="configured-tool-label">Local tools</span>
          <div className="grounding-tool-badges">
            {localTools.map((t) => (
              <span key={t} className="grounding-tool-badge tool-local">
                {t}
              </span>
            ))}
          </div>
        </div>
      )}
    </div>
  );
}

function SystemInitBlock({ message }: { message: AuditMessage }) {
  const routes = message.routes ?? [];
  const defaultRouteName =
    routes.find((r) => r.default)?.agent || routes[0]?.agent || "";
  const [selectedTab, setSelectedTab] = useState<string>(defaultRouteName);

  useEffect(() => {
    const nextDefault =
      routes.find((r) => r.default)?.agent || routes[0]?.agent || "";
    setSelectedTab(nextDefault);
  }, [message.id, routes.length]);

  const activeRoute = routes.find((r) => r.agent === selectedTab);

  return (
    <div className="message-block system">
      <div className="message-type">
        <span>System Initialization</span>
        {routes.length > 0 && (
          <span className="router-badge">
            Router ({routes.length} routes)
          </span>
        )}
      </div>
      <div className="message-content">
        <div style={{ marginBottom: "12px", opacity: 0.7 }}>
          <strong>Session ID:</strong> <code>{message.id}</code>
        </div>

        {routes.length > 0 ? (
          <div>
            <div className="route-tabs">
              {routes.map((r) => (
                <button
                  key={r.agent}
                  className={`route-tab ${selectedTab === r.agent ? "active" : ""}`}
                  onClick={() => setSelectedTab(r.agent)}
                >
                  <span>{r.agent}</span>
                  {r.default && (
                    <span className="route-default-badge">default</span>
                  )}
                </button>
              ))}
              {message.system_prompt && (
                <button
                  className={`route-tab manifest-tab ${selectedTab === "__manifest__" ? "active" : ""}`}
                  onClick={() => setSelectedTab("__manifest__")}
                >
                  Router Manifest
                </button>
              )}
            </div>

            {selectedTab === "__manifest__" ? (
              <div className="markdown">
                <pre className="code-block">
                  <code>{message.system_prompt || ""}</code>
                </pre>
              </div>
            ) : activeRoute ? (
              <div className="route-panel">
                {activeRoute.when && (
                  <div className="route-when">
                    <span className="route-when-label">When:</span>{" "}
                    <span>{activeRoute.when}</span>
                  </div>
                )}
                <ConfiguredToolsSection
                  localTools={activeRoute.tools}
                  serverTools={activeRoute.server_tools}
                />
                <div className="markdown">
                  <ReactMarkdown remarkPlugins={[remarkGfm]}>
                    {activeRoute.system_prompt || "_No system prompt configured_"}
                  </ReactMarkdown>
                </div>
              </div>
            ) : null}
          </div>
        ) : (
          <>
            <ConfiguredToolsSection
              localTools={message.tools}
              serverTools={message.server_tools}
            />
            <div className="markdown">
              <ReactMarkdown remarkPlugins={[remarkGfm]}>
                {message.system_prompt || ""}
              </ReactMarkdown>
            </div>
          </>
        )}
      </div>
    </div>
  );
}

function MessageBlock({ message, index }: { message: AuditMessage; index: number }) {
  // First message contains system prompt and ID
  if (index === 0 && message.id) {
    return <SystemInitBlock message={message} />;
  }

  // User messages (initial or subsequent)
  if (message.type === "initial_message" || message.type === "user_message") {
    return (
      <div className="message-block user">
        <div className="message-type">User Message</div>
        <div className="message-content markdown">
          <ReactMarkdown remarkPlugins={[remarkGfm]}>
            {message.content || ""}
          </ReactMarkdown>
        </div>
      </div>
    );
  }

  // Assistant message
  if (message.type === "assistant_message") {
    return (
      <div className="message-block assistant">
        <div className="message-type">Assistant</div>
        <div className="message-content markdown">
          <ReactMarkdown remarkPlugins={[remarkGfm]}>
            {message.content || ""}
          </ReactMarkdown>
        </div>
      </div>
    );
  }

  // Function call
  if (message.type === "function_call" && message.function_call) {
    return <FunctionCallBlock functionCall={message.function_call} />;
  }

  // Function response
  if (message.type === "function_response" && message.function_response) {
    return <FunctionResponseBlock functionResponse={message.function_response} />;
  }

  // Route selection (router classifier decision)
  if (message.type === "route_selection" && message.route_selection) {
    return <RouteSelectionBlock routeSelection={message.route_selection} />;
  }

  // Handoff (router switches active sub-agent)
  if (message.type === "handoff" && message.handoff) {
    return <HandoffBlock handoff={message.handoff} />;
  }

  // Compaction (conversation history summarized to fit context window)
  if (message.type === "compaction") {
    return <CompactionBlock summary={message.content || ""} />;
  }

  // Plan / todo shared-state snapshots
  if (message.type === "plan" && message.plan) {
    return <PlanBlock plan={message.plan} />;
  }

  if (message.type === "todo" && message.todo) {
    return <TodoBlock todo={message.todo} />;
  }

  // Server-side web tools (google_search, url_context, web_search, web_fetch).
  // These never appear as function_call/function_response — only as grounding
  // events. Newer audits store the payload on `grounding`; older file-mode
  // audits shoehorned it into `function_response`.
  if (message.type === "grounding") {
    const meta =
      message.grounding ??
      (message.function_response as unknown as GroundingMetadata | undefined);
    if (meta) {
      return <GroundingBlock grounding={meta} />;
    }

    return (
      <div className="message-block grounding">
        <div className="function-header">
          <div className="message-type">
            <span className="tool-icon">🌐</span>
            <span>Web tools</span>
            <span className="response-meta">no metadata</span>
          </div>
        </div>
        <div className="message-content">
          <div className="grounding-empty">
            A web-tool event was logged but no grounding payload was attached.
          </div>
        </div>
      </div>
    );
  }

  // Fallback for unknown message types
  return (
    <div className="message-block">
      <div className="message-type">{message.type || "Unknown"}</div>
      <div className="message-content">
        <pre>{JSON.stringify(message, null, 2)}</pre>
      </div>
    </div>
  );
}

function FunctionCallBlock({ functionCall }: { functionCall: { name: string; input: any } }) {
  const [collapsed, setCollapsed] = useState(false);
  const inputObj =
    functionCall.input !== null && typeof functionCall.input === "object"
      ? functionCall.input
      : {};
  const inputStr = JSON.stringify(inputObj, null, 2);
  const paramNames = Object.keys(inputObj);
  const paramCount = paramNames.length;
  const inputSize = new Blob([inputStr]).size;
  const paramPreview = paramNames.length > 0 
    ? paramNames.slice(0, 3).join(', ') + (paramNames.length > 3 ? '...' : '')
    : 'no parameters';

  return (
    <div className="message-block function">
      <div className="function-header">
        <div className="message-type">
          <span className="tool-icon">🔧</span>
          <span>Function Call: <strong>{functionCall.name}</strong></span>
          <span className="response-meta">
            {paramCount} {paramCount === 1 ? 'parameter' : 'parameters'} • {formatBytes(inputSize)}
          </span>
        </div>
        <button 
          className="collapse-btn"
          onClick={() => setCollapsed(!collapsed)}
        >
          {collapsed ? "▶ Show" : "▼ Hide"}
        </button>
      </div>
      {collapsed && paramNames.length > 0 && (
        <div className="collapsed-preview">
          <code>{paramPreview}</code>
        </div>
      )}
      {!collapsed && (
        <div className="message-content">
          <div className="response-header">
            <span className="response-type-badge json-badge">Input Parameters</span>
            <span className="response-meta-info">
              {paramCount} {paramCount === 1 ? 'param' : 'params'} • {formatBytes(inputSize)}
            </span>
          </div>
          <div className="json-block-wrapper">
            <CopyButton content={inputStr} />
            <pre className="json-block">
              <code dangerouslySetInnerHTML={{ __html: highlightJSON(inputStr) }} />
            </pre>
          </div>
        </div>
      )}
    </div>
  );
}

function FunctionResponseBlock({ 
  functionResponse 
}: { 
  functionResponse: { name: string; response: string } 
}) {
  const [collapsed, setCollapsed] = useState(false);
  const parsed = parseToolResponse(functionResponse.response);
  const responseTypeIcon = getResponseTypeIcon(parsed.type);
  
  return (
    <div className="message-block function-response">
      <div className="function-header">
        <div className="message-type">
          <span className="tool-icon">{responseTypeIcon}</span>
          <span>Function Response: <strong>{functionResponse.name}</strong></span>
          <span className="response-meta">{getResponseMetadata(parsed)}</span>
        </div>
        <button 
          className="collapse-btn"
          onClick={() => setCollapsed(!collapsed)}
        >
          {collapsed ? "▶ Show" : "▼ Hide"}
        </button>
      </div>
      {!collapsed && (
        <div className="message-content">
          <ResponseContent parsed={parsed} />
        </div>
      )}
    </div>
  );
}

function RouteSelectionBlock({
  routeSelection,
}: {
  routeSelection: {
    route: string;
    confidence: number;
    reason: string;
    latency_ms: number;
  };
}) {
  const confidencePct = (routeSelection.confidence * 100).toFixed(1);
  const confidenceClass =
    routeSelection.confidence >= 0.75
      ? "high"
      : routeSelection.confidence >= 0.4
        ? "medium"
        : "low";

  return (
    <div className="message-block route-selection">
      <div className="message-type">
        <span className="tool-icon">🧭</span>
        <span>
          Route Selection: <strong>{routeSelection.route}</strong>
        </span>
        <span className="response-meta">{routeSelection.latency_ms} ms</span>
      </div>
      <div className="message-content">
        <div className="response-metadata">
          <div className="metadata-item">
            <span className="metadata-key">Route:</span>
            <code className="metadata-value">{routeSelection.route}</code>
          </div>
          <div className="metadata-item">
            <span className="metadata-key">Confidence:</span>
            <code className={`metadata-value confidence-${confidenceClass}`}>
              {confidencePct}%
            </code>
          </div>
          <div className="metadata-item">
            <span className="metadata-key">Latency:</span>
            <code className="metadata-value">{routeSelection.latency_ms} ms</code>
          </div>
          {routeSelection.reason && (
            <div className="metadata-item reason">
              <span className="metadata-key">Reason:</span>
              <span className="metadata-reason">{routeSelection.reason}</span>
            </div>
          )}
        </div>
      </div>
    </div>
  );
}

function HandoffBlock({
  handoff,
}: {
  handoff: NonNullable<AuditMessage["handoff"]>;
}) {
  const [promptCollapsed, setPromptCollapsed] = useState(true);
  const [summaryCollapsed, setSummaryCollapsed] = useState(false);

  return (
    <div className="message-block handoff">
      <div className="message-type">
        <span className="tool-icon">🤝</span>
        <span>
          Handoff: <strong>{handoff.from}</strong>{" "}
          <span className="handoff-arrow">→</span>{" "}
          <strong>{handoff.to}</strong>
        </span>
        {handoff.drop_history !== undefined && (
          <span
            className={`handoff-history-badge ${handoff.drop_history ? "cleared" : "preserved"}`}
            title={
              handoff.drop_history
                ? "Prior conversation history was cleared before starting the incoming agent"
                : "Full prior conversation history was preserved for the incoming agent"
            }
          >
            {handoff.drop_history ? "History cleared" : "History preserved"}
          </span>
        )}
      </div>
      <div className="message-content">
        <ConfiguredToolsSection
          localTools={handoff.tools}
          serverTools={handoff.server_tools}
        />

        {handoff.system_prompt && (
          <div className="handoff-section">
            <div className="handoff-section-header">
              <span className="code-label">
                System Prompt for <code>{handoff.to}</code>
              </span>
              <button
                className="collapse-btn"
                onClick={() => setPromptCollapsed(!promptCollapsed)}
              >
                {promptCollapsed ? "▶ Show" : "▼ Hide"}
              </button>
            </div>
            {!promptCollapsed && (
              <div className="markdown handoff-prompt">
                <ReactMarkdown remarkPlugins={[remarkGfm]}>
                  {handoff.system_prompt}
                </ReactMarkdown>
              </div>
            )}
          </div>
        )}

        {handoff.summary && (
          <div className="handoff-section">
            <div className="handoff-section-header">
              <span className="code-label">Handoff Summary</span>
              <button
                className="collapse-btn"
                onClick={() => setSummaryCollapsed(!summaryCollapsed)}
              >
                {summaryCollapsed ? "▶ Show" : "▼ Hide"}
              </button>
            </div>
            {!summaryCollapsed && (
              <div className="markdown handoff-summary">
                <ReactMarkdown remarkPlugins={[remarkGfm]}>
                  {handoff.summary}
                </ReactMarkdown>
              </div>
            )}
          </div>
        )}
      </div>
    </div>
  );
}

function CompactionBlock({ summary }: { summary: string }) {
  const [collapsed, setCollapsed] = useState(true);
  const lineCount = summary.split("\n").length;
  const byteSize = new Blob([summary]).size;

  return (
    <div className="message-block compaction">
      <div className="function-header">
        <div className="message-type">
          <span className="tool-icon">🗜️</span>
          <span>Conversation Compacted</span>
          <span className="response-meta">
            {lineCount} {lineCount === 1 ? "line" : "lines"} • {formatBytes(byteSize)}
          </span>
        </div>
        <button
          className="collapse-btn"
          onClick={() => setCollapsed(!collapsed)}
        >
          {collapsed ? "▶ Show summary" : "▼ Hide summary"}
        </button>
      </div>
      {!collapsed && (
        <div className="message-content markdown">
          <ReactMarkdown remarkPlugins={[remarkGfm]}>{summary}</ReactMarkdown>
        </div>
      )}
    </div>
  );
}

function GroundingBlock({ grounding }: { grounding: GroundingMetadata }) {
  const [collapsed, setCollapsed] = useState(false);
  const tools = resolveGroundingTools(grounding);
  const queries = grounding.web_search_queries ?? [];
  const sources = grounding.sources ?? [];
  const retrieved = grounding.retrieved_urls ?? [];
  const totalRefs = sources.length + retrieved.length;
  const toolLabel =
    tools.length > 0 ? tools.join(" · ") : "server-side web activity";
  const previewBits: string[] = [];
  if (queries[0]) {
    previewBits.push(queries[0]);
  } else if (retrieved[0]) {
    previewBits.push(retrieved[0].url);
  } else if (sources[0]) {
    previewBits.push(sources[0].title || sources[0].uri || "source");
  }

  return (
    <div className="message-block grounding">
      <div className="function-header">
        <div className="message-type">
          <span className="tool-icon">🌐</span>
          <span>
            Web tools: <strong>{toolLabel}</strong>
          </span>
          <span className="response-meta">
            {queries.length} {queries.length === 1 ? "query" : "queries"} •{" "}
            {retrieved.length}{" "}
            {retrieved.length === 1 ? "URL fetch" : "URL fetches"} •{" "}
            {totalRefs} {totalRefs === 1 ? "reference" : "references"}
          </span>
        </div>
        <button
          className="collapse-btn"
          onClick={() => setCollapsed(!collapsed)}
        >
          {collapsed ? "▶ Show" : "▼ Hide"}
        </button>
      </div>
      {tools.length > 0 && (
        <div className="grounding-tool-badges">
          {tools.map((t) => (
            <span key={t} className={`grounding-tool-badge tool-${t}`}>
              {t}
            </span>
          ))}
        </div>
      )}
      {collapsed && previewBits.length > 0 && (
        <div className="collapsed-preview">
          <code>{previewBits[0]}</code>
        </div>
      )}
      {!collapsed && (
        <div className="message-content">
          {queries.length > 0 && (
            <div className="grounding-section">
              <div className="grounding-section-label">
                Search queries
                <span className="grounding-section-tool">google_search / web_search</span>
              </div>
              <ul className="grounding-queries">
                {queries.map((q, i) => (
                  <li key={i}>
                    <code>{q}</code>
                  </li>
                ))}
              </ul>
            </div>
          )}
          {retrieved.length > 0 && (
            <div className="grounding-section">
              <div className="grounding-section-label">
                Retrieved URLs
                <span className="grounding-section-tool">url_context / web_fetch</span>
              </div>
              <ul className="grounding-sources">
                {retrieved.map((r, i) => (
                  <li key={i} className="grounding-source">
                    <a
                      href={r.url}
                      target="_blank"
                      rel="noopener noreferrer"
                      className="grounding-source-title"
                    >
                      {r.url}
                    </a>
                    {r.status && (
                      <span
                        className={`grounding-status status-${r.status.toLowerCase()}`}
                      >
                        {r.status}
                      </span>
                    )}
                  </li>
                ))}
              </ul>
            </div>
          )}
          {sources.length > 0 && (
            <div className="grounding-section">
              <div className="grounding-section-label">
                Sources
                <span className="grounding-section-tool">grounding citations</span>
              </div>
              <ul className="grounding-sources">
                {sources.map((s, i) => (
                  <li key={i} className="grounding-source">
                    {s.uri ? (
                      <a
                        href={s.uri}
                        target="_blank"
                        rel="noopener noreferrer"
                        className="grounding-source-title"
                      >
                        {s.title || s.uri}
                      </a>
                    ) : (
                      <span className="grounding-source-title">
                        {s.title || "(untitled)"}
                      </span>
                    )}
                    {s.snippet && (
                      <div className="grounding-source-snippet">{s.snippet}</div>
                    )}
                  </li>
                ))}
              </ul>
            </div>
          )}
          {queries.length === 0 &&
            sources.length === 0 &&
            retrieved.length === 0 && (
              <div className="grounding-empty">
                No grounding metadata was reported for this web-tool turn.
              </div>
            )}
        </div>
      )}
    </div>
  );
}

function ResponseContent({ parsed }: { parsed: ParsedToolResponse }) {
  const [showRaw, setShowRaw] = useState(false);

  if (parsed.type === "structured") {
    return (
      <div className="structured-response">
        {/* Metadata section */}
        {parsed.metadata && Object.keys(parsed.metadata).length > 0 && (
          <div className="response-metadata">
            {Object.entries(parsed.metadata).map(([key, value]) => (
              <div key={key} className="metadata-item">
                <span className="metadata-key">{formatMetadataKey(key)}:</span>
                <code className="metadata-value">{value}</code>
                {key === "filePath" && <CopyButton content={value} small />}
              </div>
            ))}
          </div>
        )}

        {/* Content section with collapse */}
        {parsed.content && (
          <CollapsibleCode 
            content={parsed.content} 
            language={detectLanguage(parsed.metadata?.filePath)}
          />
        )}

        {/* Toggle to show raw */}
        <button 
          className="show-raw-btn"
          onClick={() => setShowRaw(!showRaw)}
        >
          {showRaw ? "Hide Raw" : "Show Raw"}
        </button>

        {showRaw && (
          <div className="raw-response">
            <CopyButton content={parsed.raw} />
            <pre>{parsed.raw}</pre>
          </div>
        )}
      </div>
    );
  }

  if (parsed.type === "json") {
    const jsonObj = JSON.parse(parsed.raw);
    const isArray = Array.isArray(jsonObj);
    const isObject = jsonObj !== null && typeof jsonObj === "object" && !isArray;
    let label: string;
    let metaInfo: string;
    if (isArray) {
      label = "JSON Array";
      metaInfo = `${jsonObj.length} items`;
    } else if (isObject) {
      label = "JSON Object";
      metaInfo = `${Object.keys(jsonObj).length} keys`;
    } else {
      label = jsonObj === null ? "JSON null" : `JSON ${typeof jsonObj}`;
      metaInfo = String(jsonObj);
    }

    return (
      <div className="json-response">
        <div className="response-header">
          <span className="response-type-badge json-badge">
            {label}
          </span>
          <span className="response-meta-info">
            {metaInfo} • {formatBytes(new Blob([parsed.raw]).size)}
          </span>
        </div>
        <div className="json-block-wrapper">
          <CopyButton content={parsed.raw} />
          <pre className="json-block">
            <code dangerouslySetInnerHTML={{ __html: highlightJSON(parsed.raw) }} />
          </pre>
        </div>
      </div>
    );
  }

  // Plain text
  return (
    <div className="text-response">
      <CopyButton content={parsed.raw} />
      <div className="markdown">
        <ReactMarkdown remarkPlugins={[remarkGfm]}>
          {parsed.raw}
        </ReactMarkdown>
      </div>
    </div>
  );
}

function CollapsibleCode({ 
  content, 
  language 
}: { 
  content: string; 
  language?: string 
}) {
  const lines = content.split('\n');
  const [expanded, setExpanded] = useState(lines.length <= 20);
  const displayLines = expanded ? lines : lines.slice(0, 20);

  return (
    <div className="collapsible-code">
      <div className="code-header">
        <span className="code-label">Content ({lines.length} lines)</span>
        <CopyButton content={content} small />
      </div>
      <pre className="code-block">
        <code>{displayLines.join('\n')}</code>
      </pre>
      {lines.length > 20 && (
        <button 
          className="expand-btn"
          onClick={() => setExpanded(!expanded)}
        >
          {expanded ? `▲ Collapse (${lines.length - 20} lines hidden)` : `▼ Show all (${lines.length - 20} more lines)`}
        </button>
      )}
    </div>
  );
}

function CopyButton({ content, small = false }: { content: string; small?: boolean }) {
  const [copied, setCopied] = useState(false);

  const handleCopy = async () => {
    await navigator.clipboard.writeText(content);
    setCopied(true);
    setTimeout(() => setCopied(false), 2000);
  };

  return (
    <button 
      className={`copy-btn ${small ? 'small' : ''}`}
      onClick={handleCopy}
      title="Copy to clipboard"
    >
      {copied ? "✓" : "📋"}
    </button>
  );
}

function PlanBlock({ plan }: { plan: NonNullable<AuditMessage["plan"]> }) {
  const [collapsed, setCollapsed] = useState(false);

  return (
      <div className="message-block plan">
        <div className="function-header">
          <div className="message-type">
            <span className="tool-icon">📋</span>
            <span>Plan: <strong>{plan.title}</strong></span>
          </div>
          <button
              className="collapse-btn"
              onClick={() => setCollapsed(!collapsed)}
          >
            {collapsed ? "▶ Show" : "▼ Hide"}
          </button>
        </div>
        {!collapsed && (
            <div className="message-content">
              {plan.description && (
                  <div className="plan-description markdown">
                    <ReactMarkdown remarkPlugins={[remarkGfm]}>{plan.description}</ReactMarkdown>
                  </div>
              )}
              <ul className="plan-steps">
                {plan.steps?.map((step) => (
                    <li key={step.id} className={`plan-step status-${step.status}`}>
                      <span className="step-id">[{step.id}]</span>
                      <span className="step-status">[{step.status}]</span>
                      <span className="step-description">{step.description}</span>
                    </li>
                ))}
              </ul>
            </div>
        )}
      </div>
  );
}

function TodoBlock({ todo }: { todo: NonNullable<AuditMessage["todo"]> }) {
  const [collapsed, setCollapsed] = useState(false);

  return (
      <div className="message-block plan">
        <div className="function-header">
          <div className="message-type">
            <span className="tool-icon">📝</span>
            <span>Todo List</span>
          </div>
          <button
              className="collapse-btn"
              onClick={() => setCollapsed(!collapsed)}
          >
            {collapsed ? "▶ Show" : "▼ Hide"}
          </button>
        </div>
        {!collapsed && (
            <div className="message-content">
              <ul className="plan-steps">
                {todo.map((task) => (
                    <li key={task.ID} className={`plan-step status-${task.Status}`}>
                      <span className="step-id">[{task.ID}]</span>
                      <span className="step-status">[{task.Status}]</span>
                      <span className="step-description">{task.Description}</span>
                    </li>
                ))}
              </ul>
            </div>
        )}
      </div>
  );
}

// Utility functions

function parseToolResponse(response: string): ParsedToolResponse {
  // Try to parse as JSON first
  try {
    const parsed = JSON.parse(response);
    return {
      type: "json",
      raw: JSON.stringify(parsed, null, 2),
    };
  } catch {
    // Not JSON
  }

  // Check for structured XML-like response
  const xmlTagPattern = /<(\w+)>(.*?)<\/\1>/gs;
  const matches = Array.from(response.matchAll(xmlTagPattern));
  
  if (matches.length > 0) {
    const metadata: Record<string, string> = {};
    let content = "";

    for (const match of matches) {
      const [, tag, value] = match;
      if (tag === "content") {
        content = value.trim();
      } else {
        metadata[tag] = value.trim();
      }
    }

    return {
      type: "structured",
      metadata,
      content,
      raw: response,
    };
  }

  // Plain text
  return {
    type: "text",
    raw: response,
  };
}

function getResponseMetadata(parsed: ParsedToolResponse): string {
  if (parsed.type === "structured" && parsed.content) {
    const lines = parsed.content.split('\n').length;
    const size = new Blob([parsed.content]).size;
    return `${lines} lines, ${formatBytes(size)}`;
  }
  
  const size = new Blob([parsed.raw]).size;
  return formatBytes(size);
}

function getResponseTypeIcon(type: string): string {
  switch (type) {
    case "json":
      return "📊"; // JSON data
    case "structured":
      return "📄"; // Structured document
    case "text":
      return "📝"; // Plain text
    default:
      return "✓"; // Default checkmark
  }
}

function formatBytes(bytes: number): string {
  if (bytes < 1024) return bytes + " B";
  if (bytes < 1024 * 1024) return (bytes / 1024).toFixed(1) + " KB";
  return (bytes / (1024 * 1024)).toFixed(1) + " MB";
}

function formatMetadataKey(key: string): string {
  // Convert camelCase or snake_case to Title Case
  return key
    .replace(/([A-Z])/g, ' $1')
    .replace(/_/g, ' ')
    .replace(/^./, str => str.toUpperCase())
    .trim();
}

function detectLanguage(filePath?: string): string | undefined {
  if (!filePath) return undefined;
  
  const ext = filePath.split('.').pop()?.toLowerCase();
  const langMap: Record<string, string> = {
    'js': 'javascript',
    'ts': 'typescript',
    'tsx': 'typescript',
    'jsx': 'javascript',
    'py': 'python',
    'go': 'go',
    'rs': 'rust',
    'java': 'java',
    'cpp': 'cpp',
    'c': 'c',
    'sh': 'bash',
    'yaml': 'yaml',
    'yml': 'yaml',
    'json': 'json',
    'html': 'html',
    'css': 'css',
    'md': 'markdown',
  };
  
  return ext ? langMap[ext] : undefined;
}

// Simple JSON syntax highlighting (HTML-escaped to prevent XSS)
function highlightJSON(json: string): string {
  const escaped = json
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;");

  return escaped
    .replace(/("([^"\\]|\\.)*")\s*:/g, '<span style="color: #9cdcfe">$1</span>:') // Keys
    .replace(/:\s*("([^"\\]|\\.)*")/g, ': <span style="color: #ce9178">$1</span>') // String values
    .replace(/:\s*(-?\d+\.?\d*)/g, ': <span style="color: #b5cea8">$1</span>') // Numbers
    .replace(/:\s*(true|false)/g, ': <span style="color: #569cd6">$1</span>') // Booleans
    .replace(/:\s*(null)/g, ': <span style="color: #569cd6">$1</span>'); // Null
}

// Mount the app
const root = createRoot(document.getElementById("root")!);
root.render(<App />);
