import { AskUserPrompt, SecretActionPrompt } from "../../components/index.js";
import { ChatBoundary } from "../../components/ChatBoundary/ChatBoundary.jsx";

// Only blocking questions scroll with the transcript. The grid puts secrets first.
export function pendingPromptsTail(session, grid = false) {
  const ask = session.pendingAsk;
  const secret = session.pendingSecrets?.[0];
  if ((!ask || ask.async) && !secret) return null;
  const question = ask && !ask.async && <ChatBoundary key={ask.id} sessionId={session.id} kind="ask_user" prompt="question">
    <AskUserPrompt session={session} />
  </ChatBoundary>;
  const password = secret && <ChatBoundary key={secret.id} sessionId={session.id} kind="run_with_secret" prompt="password request">
    <SecretActionPrompt session={session} />
  </ChatBoundary>;
  return grid ? [password, question] : [question, password];
}
