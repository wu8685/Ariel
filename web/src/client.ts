import { validateEnvelope } from "./protocol";
import { newRequestID } from "./ids";
import type { ArielProtocolV1Envelope, Response } from "./generated/protocol";
import { isPairingCredential } from "./pairing";

export type ConnectionStatus = "disconnected" | "connecting" | "ready" | "invalid" | "incompatible";
export function isWebPIN(value: string): boolean { return /^[0-9]{6}$/.test(value); }
type Method = "turn.edit" | "turn.edit.read" | "model.catalog.read" | "thread.settings.read" | "thread.settings.update" | "thread.settings.watch" | "thread.settings.unwatch" | "auth.pair.create" | "auth.pair.cancel" | "device.list" | "thread.create" | "thread.bootstrap" | "thread.archive.update" | "thread.archive.undo" | "thread.name.update" | "thread.pin.update" | "thread.list" | "thread.read" | "thread.history" | "thread.history.items" | "thread.image" | "thread.activity.read" | "thread.subscribe" | "thread.unsubscribe" | "thread.cache.read" | "thread.cache.watch" | "thread.cache.unwatch" | "thread.cache.promote" | "file.context.changes" | "file.context.read" | "file.context.asset.read" | "file.context.reference.read" | "workspace.files.list" | "workspace.file.read" | "turn.start" | "turn.interrupt" | "queue.add" | "queue.update" | "queue.delete" | "queue.reorder" | "queue.steer" | "interaction.respond" | "puck.list" | "puck.create" | "puck.update" | "puck.delete" | "puck.message.send" | "puck.message.react" | "puck.read" | "puck.stop" | "puck.question.answer" | "puck.history" | "puck.watch" | "puck.unwatch" | "puck.task.list" | "puck.authorization.list" | "puck.authorization.decide" | "puck.group.list" | "puck.group.create" | "puck.group.history" | "puck.group.message.send" | "puck.group.update" | "puck.group.relay.setEnabled" | "puck.section.list" | "puck.section.create" | "puck.section.rename" | "puck.section.delete" | "puck.section.collapse" | "puck.section.move" | "puck.memory.list" | "puck.memory.delete";
type Pending = { method: Method; finish: (response: Response) => void; timer: ReturnType<typeof setTimeout> };

function retryableRead(method: Method): boolean {
	if(method==="turn.edit.read")return true;
	if(method==="model.catalog.read"||method==="thread.settings.read"||method==="thread.settings.watch"||method==="thread.settings.unwatch")return true;
  return method === "thread.list" || method === "thread.read" || method === "thread.history" || method === "thread.history.items" || method === "thread.image" || method === "thread.activity.read" || method === "thread.cache.read" || method === "thread.cache.watch" || method === "file.context.changes" || method === "file.context.read" || method === "file.context.asset.read" || method === "file.context.reference.read" || method === "workspace.files.list" || method === "workspace.file.read";
}

function puckMutation(method: Method): boolean {
  return method === "puck.create" || method === "puck.update" || method === "puck.delete"
    || method === "puck.message.send" || method === "puck.message.react" || method === "puck.stop"
    || method === "puck.question.answer" || method === "puck.authorization.decide"
    || method === "puck.group.create" || method === "puck.group.message.send"
    || method === "puck.group.update" || method === "puck.group.relay.setEnabled"
    || method === "puck.section.create" || method === "puck.section.rename" || method === "puck.section.delete" || method === "puck.section.collapse" || method === "puck.section.move"
    || method === "puck.memory.delete";
}

export function timeoutFor(method: Method, _params: Record<string, unknown> = {}): number {
	if(method==="turn.edit")return 50000;
	if(method==="thread.settings.update")return 50000;
  if (retryableRead(method)) return 40000;
  if (method === "thread.subscribe") return 60000;
  if (puckMutation(method)) return 50000;
  if (method === "thread.create" || method === "thread.bootstrap" || method.startsWith("thread.archive.") || method === "thread.name.update" || method === "thread.pin.update" || method === "turn.start" || method === "turn.interrupt" || method.startsWith("queue.") || method === "interaction.respond") return 50000;
  return 12000;
}

export class ArielSocket {
  sessionGeneration = 0;
  private eventListeners = new Set<(event: ArielProtocolV1Envelope) => void>();
  subscribeEvents(listener: (event: ArielProtocolV1Envelope) => void): () => void { this.eventListeners.add(listener); return () => { this.eventListeners.delete(listener); }; }
  onStatus: (status: ConnectionStatus) => void = () => {};
  onEvent: (event: ArielProtocolV1Envelope) => void = () => {};
  onReady: (relayEpoch: string, sessionToken?: string) => void = () => {};
  private ws: WebSocket | null = null;
  private token = "";
  private ready = false;
  private retry = 0;
  private retryTimer: ReturnType<typeof setTimeout> | null = null;
  private helloTimer: ReturnType<typeof setTimeout> | null = null;
  private pending = new Map<string, Pending>();

  constructor(private readonly url: string, private readonly factory: (url: string) => WebSocket = url => new WebSocket(url)) {}

  connect(token: string) {
    this.disconnect();
    this.token = token;
    if (token) this.open();
  }

  disconnect() {
    this.token = "";
    this.ready = false;
    if (this.retryTimer) clearTimeout(this.retryTimer);
    if (this.helloTimer) clearTimeout(this.helloTimer);
    this.retryTimer = null;
    this.helloTimer = null;
    const ws = this.ws;
    this.ws = null;
    ws?.close();
    this.failPending();
    this.onStatus("disconnected");
  }

  wake() {
    if (!this.token) return;
    if (this.ready && this.ws?.readyState === WebSocket.OPEN) return;
    if (this.retryTimer) clearTimeout(this.retryTimer);
    if (this.helloTimer) clearTimeout(this.helloTimer);
    this.retryTimer = null;
    this.helloTimer = null;
    const old = this.ws;
    this.ws = null;
    this.ready = false;
    old?.close();
    this.failPending();
    this.open();
  }

  request(method: Method, deviceId: string, params: Record<string, unknown>): Promise<Response> {
    const requestId = newRequestID();
    if (!this.ready || !this.ws || this.ws.readyState !== 1) return Promise.resolve(this.localFailure(requestId, "not_submitted", "DEVICE_OFFLINE"));
    if (this.pending.size >= 32) return Promise.resolve(this.localFailure(requestId, "not_submitted", "OVERLOADED"));
    const message = { type: "request", v: 1, requestId, deviceId, method, params };
    if (!validateEnvelope(message)) return Promise.resolve(this.localFailure(requestId, "not_submitted", "INVALID_ARGUMENT"));
    return new Promise(resolve => {
      const timer = setTimeout(() => {
        this.pending.delete(requestId);
        resolve(retryableRead(method) || method === "thread.subscribe"
          ? this.localFailure(requestId, "rejected", "TIMEOUT")
          : this.localFailure(requestId, "unknown", "OUTCOME_UNKNOWN"));
      }, timeoutFor(method, params));
      this.pending.set(requestId, { method, finish: resolve, timer });
      try { this.ws?.send(JSON.stringify(message)); }
      catch {
        clearTimeout(timer);
        this.pending.delete(requestId);
        resolve(this.localFailure(requestId, "unknown", "OUTCOME_UNKNOWN"));
      }
    });
  }

  private open() {
    if (!this.token) return;
    this.onStatus("connecting");
    let ws: WebSocket;
    try { ws = this.factory(this.url); }
    catch { this.scheduleReconnect(); return; }
    this.ws = ws;
    ws.onopen = () => {
      if (this.ws !== ws) return;
      ws.send(JSON.stringify({ type: "hello", v: 1, role: "web", token: this.token }));
      this.helloTimer = setTimeout(() => {
        if (this.ws === ws && !this.ready) ws.close();
      }, 5000);
    };
    ws.onmessage = event => {
      // A callback can already be queued when wake/connect retires a socket.
      // Fence before parsing or changing any shared handshake/request state.
      if (this.ws !== ws) return;
      let value: unknown;
      try { value = JSON.parse(String(event.data)); } catch { this.stopForIncompatibleProtocol(ws); return; }
      if (!validateEnvelope(value)) { this.stopForIncompatibleProtocol(ws); return; }
      if (value.type === "hello.ok") {
        if (this.ready) { this.stopForIncompatibleProtocol(ws); return; }
        if (this.helloTimer) clearTimeout(this.helloTimer);
        this.ready = true;
        this.sessionGeneration++;
        this.retry = 0;
        if (value.sessionToken) this.token = value.sessionToken;
        this.onStatus("ready");
        this.onReady(value.relayEpoch, value.sessionToken);
        return;
      }
      if (!this.ready) { this.stopForIncompatibleProtocol(ws); return; }
      if (value.type === "response") {
        const pending = this.pending.get(value.requestId);
        if (pending) { clearTimeout(pending.timer); this.pending.delete(value.requestId); pending.finish(value); }
      } else if (value.type === "event") { this.onEvent(value); for (const listener of this.eventListeners) listener(value); }
      else this.stopForIncompatibleProtocol(ws);
    };
    ws.onclose = event => {
      if (this.ws !== ws) return;
      this.ws = null;
      this.ready = false;
      if (this.helloTimer) clearTimeout(this.helloTimer);
      this.failPending();
      if (event.code === 1008 && event.reason === "unauthorized") {
        this.token = "";
        this.onStatus("invalid");
        return;
      }
      if (event.code === 1008) {
        this.token = "";
        this.onStatus("incompatible");
        return;
      }
      if (isPairingCredential(this.token)) {
        this.token = "";
        this.onStatus("invalid");
        return;
      }
      this.onStatus("disconnected");
      if (this.token) this.scheduleReconnect();
    };
  }

  private stopForIncompatibleProtocol(ws: WebSocket) {
    if (this.ws !== ws) return;
    this.ws = null;
    this.token = "";
    this.ready = false;
    if (this.retryTimer) clearTimeout(this.retryTimer);
    if (this.helloTimer) clearTimeout(this.helloTimer);
    this.retryTimer = null;
    this.helloTimer = null;
    this.failPending();
    this.onStatus("incompatible");
    ws.close();
  }

  private scheduleReconnect() {
    const base = Math.min(15000, 1000 * 2 ** Math.min(this.retry++, 4));
    this.retryTimer = setTimeout(() => this.open(), base * (0.8 + Math.random() * 0.4));
  }

  private failPending() {
    for (const [id, pending] of this.pending) {
      clearTimeout(pending.timer);
      pending.finish(pending.method === "thread.subscribe"
        ? this.localFailure(id, "rejected", "RESYNC_REQUIRED")
        : this.localFailure(id, "unknown", "OUTCOME_UNKNOWN"));
    }
    this.pending.clear();
  }

  private localFailure(requestId: string, outcome: "rejected" | "unknown" | "not_submitted", code: "DEVICE_OFFLINE" | "OVERLOADED" | "INVALID_ARGUMENT" | "OUTCOME_UNKNOWN" | "RESYNC_REQUIRED" | "TIMEOUT"): Response {
    return { type: "response", v: 1, requestId, outcome, error: { code, message: code } };
  }
}
