// A session preference can outlive a provider change. It is not evidence that
// the current model supports the switch: only the account catalog is.
export function supportsDaybreak(model) {
  return model?.provider === 'openai' && !!model.daybreakSupported;
}

// With Daybreak on, incompatible OpenAI models remain visible but disabled.
// Other providers stay selectable; Daybreak simply doesn't apply there.
export function daybreakBlocks(model, models, daybreak) {
  return !!daybreak && model?.provider === 'openai' && !supportsDaybreak(model)
    && models.some(supportsDaybreak);
}
