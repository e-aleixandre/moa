// The line above a user message that was not simply typed by the user here.
export function waypointLabel(block) {
  if (block.fromSystem) return "System";
  if (block.fromOwner) return `From the owner · ${block.fromOwner.name}`;
  if (block.fromParent) return "From the parent agent";
  if (block.fromRemoteMCP) return `Via ${block.fromRemoteMCP.name}${block.steer ? " — steer" : ""}`;
  return block.steer ? "You — steer" : undefined;
}

export function quoteAuthor(block) {
  if (block.fromSystem) return "System";
  if (block.fromOwner) return block.fromOwner.name;
  if (block.fromRemoteMCP) return `Via ${block.fromRemoteMCP.name}`;
  return "you";
}
