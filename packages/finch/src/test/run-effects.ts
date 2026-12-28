// The test environment has no DOM, and renderToStaticMarkup skips effects.
// Mocking 'react' with this runs effects during that render, so a test can see
// what they do. Effects of library components run too: mock those that need a
// DOM or set state.
export async function runEffects(original: () => Promise<unknown>): Promise<object> {
  return { ...(await original() as object), useEffect: (f: () => void) => { f(); } };
}
