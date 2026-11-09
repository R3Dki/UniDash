// Animated dashboard backgrounds drawn with WebGL. Built in: aurora, waves and grain. Anything else is the
// user's own GLSL: a fragment shader with main(), given u_time (seconds), u_res (pixels) and the colors
// u_a and u_b (the background's two colors) and u_accent.

const HEAD = `precision mediump float;
uniform float u_time;
uniform vec2 u_res;
uniform vec3 u_a, u_b, u_accent;
`;
const NOISE = `
float hash(vec2 p) { return fract(sin(dot(p, vec2(127.1, 311.7))) * 43758.5453); }
float noise(vec2 p) {
  vec2 i = floor(p), f = fract(p), u = f * f * (3.0 - 2.0 * f);
  return mix(mix(hash(i), hash(i + vec2(1, 0)), u.x), mix(hash(i + vec2(0, 1)), hash(i + vec2(1, 1)), u.x), u.y);
}
float fbm(vec2 p) { float v = 0.0, a = 0.5; for (int i = 0; i < 5; i++) { v += a * noise(p); p *= 2.0; a *= 0.5; } return v; }
`;

export const BUILT_IN = {
  aurora: NOISE + `
void main() {
  vec2 uv = gl_FragCoord.xy / u_res;
  float t = u_time * 0.04;
  vec3 c = mix(u_b, u_a, smoothstep(0.0, 1.1, uv.y));
  for (float i = 0.0; i < 3.0; i++) {
    float n = fbm(vec2(uv.x * 2.0 + t * (1.0 + i * 0.3) + i * 4.0, t * 0.5 + i));
    float y = 0.55 + i * 0.12 + 0.18 * (n - 0.5) + 0.06 * sin(uv.x * 4.0 + t * 6.0 + i * 2.0);
    float band = exp(-pow((uv.y - y) * 9.0, 2.0)) * (0.35 + 0.65 * fbm(vec2(uv.x * 8.0 - t * 3.0, i)));
    c += u_accent * band * (0.28 - i * 0.06);
  }
  gl_FragColor = vec4(c, 1.0);
}`,
  waves: `
void main() {
  vec2 uv = gl_FragCoord.xy / u_res;
  float t = u_time * 0.25;
  vec3 c = mix(u_b, u_a, smoothstep(0.0, 1.2, uv.y));
  for (float i = 1.0; i < 6.0; i++) {
    float y = 0.62 - i * 0.1 + 0.04 * sin(uv.x * (2.0 + i * 0.7) + t * (0.7 + i * 0.2) + i) + 0.02 * sin(uv.x * 7.0 - t * 1.3 + i * 3.0);
    c = mix(c, mix(c, u_accent, 0.09), smoothstep(y + 0.004, y - 0.004, uv.y));
  }
  gl_FragColor = vec4(c, 1.0);
}`,
  grain: NOISE + `
void main() {
  vec2 uv = gl_FragCoord.xy / u_res;
  float t = u_time * 0.1;
  vec2 glow = vec2(0.2 + 0.08 * sin(t), 1.0 + 0.05 * cos(t * 0.7));
  vec3 c = mix(u_a, u_b, smoothstep(0.0, 0.95, distance(uv * vec2(u_res.x / u_res.y, 1.0), glow * vec2(u_res.x / u_res.y, 1.0))));
  c += u_accent * 0.08 * smoothstep(0.7, 0.0, distance(uv, vec2(1.0, 1.0)));
  c += (hash(gl_FragCoord.xy + floor(u_time * 12.0) * 17.0) - 0.5) * 0.05;
  gl_FragColor = vec4(c, 1.0);
}`,
};

export const TEMPLATE = `// Your own shader. You get u_time (seconds), u_res (pixels),
// and the colors u_a, u_b (the background's two colors) and u_accent.
void main() {
  vec2 uv = gl_FragCoord.xy / u_res;
  vec3 c = mix(u_b, u_a, uv.y);
  c += u_accent * 0.15 * (0.5 + 0.5 * sin(uv.x * 6.0 + u_time));
  gl_FragColor = vec4(c, 1.0);
}`;

const vec = hex => /^#[0-9a-f]{6}$/i.test(hex) ? [1, 3, 5].map(i => parseInt(hex.slice(i, i + 2), 16) / 255) : [0, 0, 0];
const none = { colors() {}, stop() {} };

// shader draws src (a built-in name or GLSL) on a canvas in box until stop(). It runs at half resolution and
// 30 frames a second, which is plenty for a soft background, and draws one still frame for reduced motion.
// fail gets the error when it can't run.
export function shader(box, src, colors, fail) {
  const canvas = document.createElement('canvas');
  const gl = canvas.getContext('webgl', { antialias: false, depth: false, powerPreference: 'low-power' });
  if (!gl) {
    fail('WebGL is not available in this browser');
    return none;
  }
  const compile = (type, code) => {
    const s = gl.createShader(type);
    gl.shaderSource(s, code);
    gl.compileShader(s);
    if (!gl.getShaderParameter(s, gl.COMPILE_STATUS)) throw new Error(gl.getShaderInfoLog(s));
    return s;
  };
  const prog = gl.createProgram();
  try {
    gl.attachShader(prog, compile(gl.VERTEX_SHADER, 'attribute vec2 p; void main() { gl_Position = vec4(p, 0.0, 1.0); }'));
    gl.attachShader(prog, compile(gl.FRAGMENT_SHADER, HEAD + (BUILT_IN[src] || src)));
    gl.linkProgram(prog);
    if (!gl.getProgramParameter(prog, gl.LINK_STATUS)) throw new Error(gl.getProgramInfoLog(prog));
  } catch (e) { // line numbers as the user wrote them, without HEAD's lines
    fail(String(e.message).replace(/\0/g, '').trim().replace(/\b0:(\d+):/g, (_, n) => `line ${n - HEAD.split('\n').length + 1}:`));
    gl.getExtension('WEBGL_lose_context')?.loseContext();
    return none;
  }
  gl.useProgram(prog);
  gl.bindBuffer(gl.ARRAY_BUFFER, gl.createBuffer());
  gl.bufferData(gl.ARRAY_BUFFER, new Float32Array([-1, -1, 3, -1, -1, 3]), gl.STATIC_DRAW);
  const p = gl.getAttribLocation(prog, 'p');
  gl.enableVertexAttribArray(p);
  gl.vertexAttribPointer(p, 2, gl.FLOAT, false, 0, 0);
  const u = name => gl.getUniformLocation(prog, name);
  const time = u('u_time'), res = u('u_res'), cs = [u('u_a'), u('u_b'), u('u_accent')];

  const still = matchMedia('(prefers-reduced-motion: reduce)').matches;
  const t0 = performance.now();
  const draw = now => {
    gl.uniform1f(time, still ? 0 : (now - t0) / 1000);
    gl.drawArrays(gl.TRIANGLES, 0, 3);
  };
  const resize = () => {
    canvas.width = Math.ceil(innerWidth / 2);
    canvas.height = Math.ceil(innerHeight / 2);
    gl.viewport(0, 0, canvas.width, canvas.height);
    gl.uniform2f(res, canvas.width, canvas.height);
    draw(performance.now());
  };
  const setColors = list => {
    list.forEach((c, i) => gl.uniform3fv(cs[i], vec(c)));
    draw(performance.now());
  };
  setColors(colors);
  resize();
  addEventListener('resize', resize);
  box.append(canvas);

  let raf = 0, last = 0;
  const frame = now => {
    raf = requestAnimationFrame(frame);
    if (now - last < 33) return;
    last = now;
    draw(now);
  };
  if (!still) raf = requestAnimationFrame(frame);
  return {
    colors: setColors,
    stop() {
      cancelAnimationFrame(raf);
      removeEventListener('resize', resize);
      gl.getExtension('WEBGL_lose_context')?.loseContext();
      canvas.remove();
    },
  };
}
