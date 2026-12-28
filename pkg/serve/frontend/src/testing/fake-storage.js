// fakeStorage — localStorage over a Map, which is what the device keeps.
export const fakeStorage = (disk) => ({
  get length() { return disk.size; }, key: (i) => [...disk.keys()][i] ?? null,
  getItem: (k) => disk.get(k) ?? null, setItem: (k, v) => disk.set(k, String(v)), removeItem: (k) => disk.delete(k),
});
