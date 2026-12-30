import { Component } from 'preact';
import { CircleMinus, RotateCcw } from 'lucide-preact';
import { containChatErrors, reportChatError } from '../../data/chat-error.js';
import './ChatBoundary.css';

export function MissingRow({ text }) {
  return typeof text === 'string' && text
    ? <div data-chat-fallback="text" class="chat-plain">{text}</div>
    : <div data-chat-fallback="step" class="zl-lg-row"><CircleMinus class="zl-tool-ico" aria-hidden="true" />Couldn't show this step</div>;
}

// Keep a failed child unmounted across stream deltas. The key is the identity
// of the row (or session), never its changing content or array position.
export class ChatBoundary extends Component {
  componentWillReceiveProps(next) {
    if (this.state.failed && next.phase !== this.props.phase) this.setState({ failed: false });
  }

  componentDidCatch(error) {
    if (!containChatErrors()) throw error;
    reportChatError(error, this.props.sessionId, this.props.kind);
    this.setState({ failed: true });
    this.props.onFailure?.();
  }

  render({ children, panel, text, block, landmark, fallback, prompt, tail }, { failed }) {
    if (!failed) return children;
    if (fallback !== undefined) return fallback;
    if (prompt) return <div class="zl-sys" role="status" data-chat-fallback="prompt">
      Couldn't show this {prompt}. {prompt === 'password request' ? 'Reopen this conversation to try again.' : 'Answer in For you.'}
    </div>;
    if (!panel) {
      const words = text ?? block?.text ?? block?.blocks?.filter(b => b.type === 'prose').map(b => b.text).join('\n\n');
      return <MissingRow text={words} />;
    }
    return <>
      <div class="zl-transcript-frame chat-retry" role={landmark ? 'main' : undefined} data-chat-fallback="conversation">
        <div role="status">Couldn't show this conversation.</div>
        <button type="button" onClick={() => this.setState({ failed: false })}>
          <RotateCcw size={16} aria-hidden="true" />Try again
        </button>
      </div>
      {tail && <div class={landmark ? 'mconv-blocking chat-tail' : 'conversation-blocking chat-tail'}>{tail}</div>}
    </>;
  }
}
