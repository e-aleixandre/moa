import "./SessionLoading.css";

export function SessionLoading() {
  return (
    <div class="session-loading" role="status">
      <div class="session-loading-lockup">
        <div class="session-loading-mark" aria-hidden="true">
          <div class="session-loading-light" />
        </div>
        <span>Loading sessions…</span>
      </div>
    </div>
  );
}
