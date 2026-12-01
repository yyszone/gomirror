/* Privacy-safe black-frame heuristic. It never reads UI hierarchy or text. */
(function (root, factory) {
  const api = factory();
  if (typeof module === 'object' && module.exports) module.exports = api;
  else root.GomirrorPrivacyScreen = api;
})(typeof globalThis !== 'undefined' ? globalThis : this, function () {
  'use strict';
  function analyzeRGBA(data, options = {}) {
    if (!data || !Number.isFinite(data.length) || data.length < 4 || data.length % 4 !== 0) {
      return { isBlack:false, meanLuma:255, darkRatio:0, maxChannel:255, pixels:0 };
    }
    const lumaLimit = Number.isFinite(options.lumaLimit) ? options.lumaLimit : 7;
    const darkChannelLimit = Number.isFinite(options.darkChannelLimit) ? options.darkChannelLimit : 13;
    const ratioLimit = Number.isFinite(options.ratioLimit) ? options.ratioLimit : 0.985;
    const maxLimit = Number.isFinite(options.maxLimit) ? options.maxLimit : 20;
    let dark = 0, luma = 0, maxChannel = 0;
    const pixels = data.length / 4;
    for (let i = 0; i < data.length; i += 4) {
      const r = data[i], g = data[i + 1], b = data[i + 2];
      luma += 0.2126 * r + 0.7152 * g + 0.0722 * b;
      const peak = Math.max(r, g, b);
      if (peak < darkChannelLimit) dark++;
      if (peak > maxChannel) maxChannel = peak;
    }
    const meanLuma = luma / pixels;
    const darkRatio = dark / pixels;
    return {
      isBlack: meanLuma < lumaLimit && darkRatio > ratioLimit && maxChannel < maxLimit,
      meanLuma,
      darkRatio,
      maxChannel,
      pixels
    };
  }
  return { analyzeRGBA };
});
