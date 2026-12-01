const assert = require('node:assert/strict');
const { analyzeRGBA } = require('../internal/httpapi/web/privacy-screen.js');

const black = new Uint8ClampedArray(20 * 32 * 4);
for (let i = 3; i < black.length; i += 4) black[i] = 255;
assert.equal(analyzeRGBA(black).isBlack, true, 'near-pure black frame should be recognized');

const darkUI = new Uint8ClampedArray(20 * 32 * 4);
for (let i = 0; i < darkUI.length; i += 4) {
  darkUI[i] = 17; darkUI[i + 1] = 27; darkUI[i + 2] = 42; darkUI[i + 3] = 255;
}
assert.equal(analyzeRGBA(darkUI).isBlack, false, 'dark but visible UI should not be classified as black');

const mixed = new Uint8ClampedArray(20 * 32 * 4);
for (let i = 0; i < mixed.length; i += 4) {
  const bright = (i / 4) % 5 === 0;
  mixed[i] = bright ? 180 : 0; mixed[i + 1] = bright ? 180 : 0; mixed[i + 2] = bright ? 180 : 0; mixed[i + 3] = 255;
}
assert.equal(analyzeRGBA(mixed).isBlack, false, 'mixed content should not be classified as black');
assert.equal(analyzeRGBA(new Uint8Array(0)).isBlack, false, 'invalid input should fail safely');
console.log('Privacy screen heuristic tests passed');
