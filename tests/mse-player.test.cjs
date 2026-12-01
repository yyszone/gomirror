const assert = require('node:assert/strict');
const { H264MSEPlayer } = require('../internal/httpapi/web/mse-player.js');

function fakeVideo(currentTime) {
  return {
    currentTime,
    seeking: false,
    paused: false,
    readyState: 2,
    play: async () => {},
  };
}

function fakeSourceBuffer(start, end) {
  const removed = [];
  return {
    updating: false,
    buffered: {
      length: 1,
      start: () => start,
      end: () => end,
    },
    remove(a, b) {
      removed.push([a, b]);
      this.updating = true;
    },
    removed,
  };
}

// Regression: if HTMLVideoElement.currentTime runs beyond buffered.end(),
// remove(start, currentTime - history) used to evict the entire MSE range.
{
  const video = fakeVideo(20);
  const player = new H264MSEPlayer(video);
  player.destroyed = false;
  player.sourceBuffer = fakeSourceBuffer(0, 10);
  player.trimBuffer();
  assert.equal(player.sourceBuffer.removed.length, 1);
  const [start, end] = player.sourceBuffer.removed[0];
  assert.equal(start, 0);
  assert.ok(end <= 7.5, `remove end ${end} must preserve at least 2.5s live media`);
}

// Regression: when the current playhead is outside the buffered range, the
// player must seek into the newest range instead of remaining frozen forever.
{
  const video = fakeVideo(2);
  const player = new H264MSEPlayer(video);
  player.destroyed = false;
  player.sourceBuffer = fakeSourceBuffer(5, 9);
  player.lastRecoveryAt = -1000;
  player.trimBuffer();
  assert.ok(video.currentTime >= 8.7 && video.currentTime <= 8.8,
    `playhead should recover near live edge, got ${video.currentTime}`);
}

console.log('MSE player regression tests passed');
