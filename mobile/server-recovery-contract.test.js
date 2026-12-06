import { expect, test } from "bun:test";

const recovery = await Bun.file("ios/App/App/MoaBridgeViewController.swift").text();

test("iOS recovery keeps Capacitor's delegate and the paired origin as its boundary", () => {
  expect(recovery).toContain("forwardingTarget(for aSelector:");
  expect(recovery).toContain("capacitorDelegate?.webView?");
  expect(recovery).toContain("NativeServerBinding.matches(retryURL)");
  expect(recovery).toContain("webView.navigationDelegate = recovery");
});

test("iOS recovery uses failures, foreground and reachability without retrying HTTP errors", () => {
  expect(recovery).toContain("didFailProvisionalNavigation");
  expect(recovery).toContain("NWPathMonitor()");
  expect(recovery).toContain("UIApplication.didBecomeActiveNotification");
  expect(recovery).toContain("retryDelays: [TimeInterval] = [1, 2, 4, 8, 15]");
  expect(recovery).not.toContain("NSURLErrorBadServerResponse");
  expect(recovery).not.toContain("NSURLErrorUserAuthenticationRequired");
});

test("iOS bridges keep WKHTTPCookieStore on MainActor, offload share inbox I/O, and invalidate ephemeral URLSessions", async () => {
  const auth = await Bun.file("ios/App/App/DeviceAuthBridge.swift").text();
  expect(auth).toContain("@MainActor\n    private func installSessionCookie");
  expect(auth).toContain("@MainActor\n    private func clearSessionCookie");
  expect(auth).toContain("defer { shortSession.finishTasksAndInvalidate() }");

  const voice = await Bun.file("ios/App/App/NativeVoiceCall.swift").text();
  expect(voice).toContain("private var onFrameValue:");
  expect(voice).toContain("captureEpoch += 1");

  const push = await Bun.file("ios/App/App/NativePushRegistration.swift").text();
  expect(push).toContain("if case .failure = result, self.operations.generation == generation {\n                self.lastRefresh = nil");

  const incoming = await Bun.file("ios/App/App/NativeIncomingCall.swift").text();
  expect(incoming).toContain("self.lastRefresh = nil");
  expect(incoming).toContain("guard let keys = PushEnvelope.deriveKeys(secret: secret.secret), let url = URL(string: relay + \"/v1/register\") else {\n            lastRefresh = nil");

  const carplay = await Bun.file("ios/App/App/CarPlayOwners.swift").text();
  expect(carplay).toContain("if oneShot {\n            target.finishTasksAndInvalidate()");

  expect(recovery).toContain('DispatchQueue(label: "moa.share-inbox"');
  expect(recovery).toContain("DocumentGeneration.shared.current == generation");
  // bindServer and clearServer bump DocumentGeneration synchronously, so their
  // responses must read the post-bump generation rather than the pre-switch one.
  const bindCase = recovery.slice(recovery.indexOf('case "bindServer":'), recovery.indexOf('case "clearServer":'));
  expect(bindCase).toContain("NativeServerBinding.bind(origin)");
  expect(bindCase).toContain("respond(id: id, value: [:], generation: DocumentGeneration.shared.current)");
  const clearCase = recovery.slice(recovery.indexOf('case "clearServer":'), recovery.indexOf('case "peek":'));
  expect(clearCase).toContain("NativeServerBinding.clear()");
  expect(clearCase).toContain("respond(id: id, value: [:], generation: DocumentGeneration.shared.current)");
});
