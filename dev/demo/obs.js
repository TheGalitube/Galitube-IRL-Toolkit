// Fake OBS for the demo: the same functions as obs-browser.
"use strict";
let scene = "IRL BRB", streaming = false;
const scenes = ["IRL Live", "IRL Weak", "IRL BRB", "Private", "At home"];
const later = (f) => setTimeout(f, 120);
const draw = () => { document.title = `OBS demo: ${scene}${streaming ? " (on air)" : ""}`; };
const fire = (n) => { draw(); window.dispatchEvent(new CustomEvent(n)); };
window.obsstudio = {
  getControlLevel: (cb) => cb(5),
  getStatus: (cb) => cb({ streaming }),
  getCurrentScene: (cb) => cb({ name: scene }),
  getScenes: (cb) => cb(scenes),
  setCurrentScene: (n) => later(() => { if (scenes.includes(n)) { scene = n; fire("obsSceneChanged"); } }),
  startStreaming: () => later(() => { streaming = true; fire("obsStreamingStarted"); }),
  stopStreaming: () => later(() => { streaming = false; fire("obsStreamingStopped"); }),
};
draw();
