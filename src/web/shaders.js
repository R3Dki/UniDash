// Animated dashboard backgrounds drawn with WebGL. Built in: aurora, waves, grain, silk, nebula, embers, fireflies,
// lava, caustics, topo, rain and synthwave. Anything else is the user's own GLSL: a fragment shader with main(), given
// u_time (seconds), u_res (pixels), u_seed (0–64, new each time it starts, so no two starts look alike) and the colors
// u_a and u_b (the background's two colors) and u_accent.

const HEAD = `#ifdef GL_FRAGMENT_PRECISION_HIGH
precision highp float;
#else
precision mediump float;
#endif
uniform float u_time, u_seed;
uniform vec2 u_res;
uniform vec3 u_a, u_b, u_accent;
`;
const NOISE = `
float hash(vec2 p) { p += u_seed; return fract(sin(dot(p, vec2(127.1, 311.7))) * 43758.5453); }
float noise(vec2 p) {
  vec2 i = floor(p), f = fract(p), u = f * f * (3.0 - 2.0 * f);
  return mix(mix(hash(i), hash(i + vec2(1, 0)), u.x), mix(hash(i + vec2(0, 1)), hash(i + vec2(1, 1)), u.x), u.y);
}
float fbm(vec2 p) { float v = 0.0, a = 0.5; for (int i = 0; i < 5; i++) { v += a * noise(p); p *= 2.0; a *= 0.5; } return v; }
`;
// A spot of light: a bright core of radius r and a soft halo four times as wide, at distance d.
const GLOW = `
float glow(float d, float r) { return smoothstep(r, 0.0, d) + 0.3 * smoothstep(r * 4.0, 0.0, d); }
`;
// stars(p) is a sky at p (in screen heights): three layers at different scales and angles so no grid shows, most stars
// faint and a few bright with a halo, blue-white to warm, each twinkling at its own pace.
const STARS = `
vec3 starLayer(vec2 p, float cells, float keep, float jitter, float halo, float k) {
  vec2 q = p * cells + k * 17.0, id = floor(q), f = fract(q) - 0.5;
  float h = hash(id + k), b = pow(hash(id + k + 1.3), 4.0);
  vec2 o = vec2(hash(id + k + 3.7), hash(id + k + 8.1)) - 0.5;
  float d = length(f - o * jitter) * u_res.y / cells;
  float tw = 0.65 + 0.35 * sin(u_time * (0.8 + 4.0 * hash(id + k + 5.0)) + h * 60.0);
  vec3 tint = mix(vec3(0.72, 0.82, 1.0), vec3(1.0, 0.86, 0.7), hash(id + k + 9.9));
  return tint * step(1.0 - keep, h) * tw * ((0.25 + 1.5 * b) * exp(-d * d / (0.45 + 2.2 * b)) + halo * b * exp(-d / 3.0));
}
vec3 stars(vec2 p) {
  mat2 r = mat2(0.8, -0.6, 0.6, 0.8);
  return starLayer(p, 64.0, 0.3, 0.7, 0.0, 0.0) + starLayer(r * p, 27.0, 0.25, 0.6, 0.0, 1.0) + starLayer(r * r * p, 11.0, 0.55, 0.5, 0.35, 2.0);
}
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
    float y = 0.62 - i * 0.1 + 0.04 * sin(uv.x * (2.0 + i * 0.7) + t * (0.7 + i * 0.2) + i + u_seed) + 0.02 * sin(uv.x * 7.0 - t * 1.3 + i * 3.0);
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
  silk: NOISE + `
void main() {
  vec2 uv = gl_FragCoord.xy / u_res, p = vec2(uv.x * u_res.x / u_res.y, uv.y);
  float t = u_time * 0.04;
  float a = p.x * 0.7 + p.y * 1.3 + fbm(p * 0.8 + vec2(t, -t * 0.6)) * 1.5 + 0.3 * sin(p.y * 2.5 + t * 3.0);
  float ph = a * 7.0 + t * 2.5, fold = 0.5 + 0.5 * sin(ph), sheen = pow(max(sin(ph + 0.8), 0.0), 10.0);
  vec3 c = mix(u_b, mix(u_b, u_a, 0.95), pow(fold, 1.6) * (0.3 + 0.7 * uv.y));
  c += u_accent * sheen * 0.2 * (0.4 + 0.6 * uv.y);
  gl_FragColor = vec4(c, 1.0);
}`,
  nebula: NOISE + STARS + `
void main() {
  vec2 uv = gl_FragCoord.xy / u_res;
  float ar = u_res.x / u_res.y, a = u_time * 0.0025;
  vec2 sky = mat2(cos(a), -sin(a), sin(a), cos(a)) * (vec2(uv.x * ar, uv.y) - vec2(0.85 * ar, 1.3)), p = sky * 1.8;
  float t = u_time * 0.01;
  vec2 q = vec2(fbm(p + t), fbm(p + vec2(5.2, 1.3) - t));
  float n = fbm(p + 2.2 * q + vec2(t * 2.0, 0.0));
  vec3 c = u_b;
  c = mix(c, u_a, smoothstep(0.32, 0.95, n) * 0.62);
  c = mix(c, u_accent, smoothstep(0.45, 0.9, n * (0.5 + q.y)) * 0.55);
  c += stars(sky) * (1.0 - 0.6 * smoothstep(0.5, 0.9, n));
  gl_FragColor = vec4(c, 1.0);
}`,
  embers: NOISE + GLOW + `
void main() {
  vec2 uv = gl_FragCoord.xy / u_res;
  float ar = u_res.x / u_res.y;
  vec3 c = mix(u_a, u_b, smoothstep(0.0, 0.85, uv.y));
  float heat = fbm(vec2(uv.x * 3.0, uv.y * 2.5 - u_time * 0.12));
  c += u_accent * 0.16 * smoothstep(0.55, 0.0, uv.y) * heat;
  for (float l = 0.0; l < 3.0; l++) {
    float s = 7.0 + l * 6.0;
    vec2 p = vec2(uv.x * ar, uv.y) * s;
    p.y -= u_time * (0.5 + l * 0.25);
    p.x += 0.25 * sin(p.y * 0.6 + l * 3.0 + u_time * 0.6);
    vec2 id = floor(p), f = fract(p) - 0.5, o = vec2(hash(id + l * 13.0), hash(id * 1.7 + l)) - 0.5;
    float r = hash(id * 2.3 + l * 7.0);
    float flicker = 0.55 + 0.45 * sin(u_time * (4.0 + r * 6.0) + r * 40.0);
    c += mix(u_accent, vec3(1.0, 0.9, 0.6), 0.35) * step(0.8, r) * glow(length(f - o * 0.6), 0.07) * flicker * smoothstep(1.05, 0.05, uv.y) * (1.0 - l * 0.25);
  }
  gl_FragColor = vec4(c, 1.0);
}`,
  fireflies: NOISE + GLOW + `
void main() {
  vec2 uv = gl_FragCoord.xy / u_res;
  float ar = u_res.x / u_res.y;
  vec3 c = mix(u_b, u_a, smoothstep(-0.2, 1.1, uv.y));
  float mist = fbm(vec2(uv.x * 2.2 + u_time * 0.02, uv.y * 5.0 - u_time * 0.01));
  c = mix(c, mix(u_a, vec3(0.8), 0.15), 0.35 * smoothstep(0.4, 0.9, mist) * smoothstep(0.8, 0.0, uv.y));
  for (float l = 0.0; l < 2.0; l++) {
    vec2 p = vec2(uv.x * ar, uv.y) * (4.0 + l * 3.5) + l * 7.3;
    vec2 id = floor(p), f = fract(p);
    float r = hash(id + l * 5.0);
    vec2 at = 0.5 + 0.3 * vec2(sin(u_time * (0.15 + r * 0.25) + r * 6.3), cos(u_time * (0.12 + r * 0.2) + r * 12.0));
    float blink = pow(0.5 + 0.5 * sin(u_time * (0.5 + r) + r * 30.0), 5.0);
    c += u_accent * step(0.5, r) * blink * glow(length(f - at), 0.045) * (1.0 - l * 0.35);
  }
  gl_FragColor = vec4(c, 1.0);
}`,
  lava: `
void main() {
  vec2 uv = gl_FragCoord.xy / u_res;
  float ar = u_res.x / u_res.y;
  vec2 p = vec2(uv.x * ar, uv.y);
  float f = 0.0;
  for (float i = 0.0; i < 8.0; i++) {
    vec2 at = vec2((0.1 + 0.8 * fract(i * 0.618 + u_seed * 0.37)) * ar + 0.1 * sin(u_time * 0.11 + i * 2.0 + u_seed),
      0.5 + 0.55 * sin(u_time * (0.045 + 0.012 * i) + i * 1.9));
    float r = 0.07 + 0.06 * fract(i * 0.73 + u_seed * 0.11);
    vec2 d = p - at;
    f += r * r / dot(d, d);
  }
  vec3 c = mix(u_b, mix(u_b, u_a, 0.25), uv.y) + u_a * 0.22 * smoothstep(0.25, 1.0, f);
  vec3 wax = mix(u_a, u_accent, clamp(uv.y * 1.2 - 0.1 + 0.1 * sin(u_time * 0.1), 0.0, 1.0));
  c = mix(c, wax * (0.85 + 0.2 * smoothstep(1.0, 3.0, f)), smoothstep(0.92, 1.08, f));
  gl_FragColor = vec4(c, 1.0);
}`,
  caustics: NOISE + `
float cells(vec2 p, float t) {
  vec2 i = floor(p), f = fract(p);
  float a = 8.0, b = 8.0;
  for (float y = -1.0; y <= 1.0; y++) for (float x = -1.0; x <= 1.0; x++) {
    vec2 n = vec2(x, y), h = vec2(hash(i + n), hash(i + n + 17.3));
    float d = length(n + 0.5 + 0.4 * sin(t + 6.2831 * h) - f);
    if (d < a) { b = a; a = d; } else if (d < b) b = d;
  }
  return b - a;
}
void main() {
  vec2 uv = gl_FragCoord.xy / u_res, p = vec2(uv.x * u_res.x / u_res.y, uv.y);
  float t = u_time * 0.5;
  vec2 w = p + 0.14 * vec2(noise(p * 3.0 + t * 0.3), noise(p * 3.0 - t * 0.3));
  float k = smoothstep(0.12, 0.0, cells(w * 5.0, t)) + 0.6 * smoothstep(0.1, 0.0, cells(w * 8.0 + 3.0, t * 1.3));
  vec3 c = mix(u_b, u_a, smoothstep(-0.1, 1.2, uv.y));
  float rays = smoothstep(0.55, 1.0, noise(vec2(p.x * 4.0 + p.y * 1.5 + t * 0.15, 0.5))) * smoothstep(0.2, 1.0, uv.y);
  c += u_accent * (k * 0.16 * (0.3 + 0.7 * uv.y) + rays * 0.08);
  gl_FragColor = vec4(c, 1.0);
}`,
  topo: NOISE + `
float height(vec2 p) { return fbm(p + vec2(u_time * 0.012, u_time * 0.008)) + 0.4 * noise(p * 0.5 - u_time * 0.01); }
void main() {
  vec2 uv = gl_FragCoord.xy / u_res, p = vec2(uv.x * u_res.x / u_res.y, uv.y) * 2.4;
  float e = 1.5 / u_res.y, h = height(p);
  float slope = length(vec2(height(p + vec2(e, 0.0)) - h, height(p + vec2(0.0, e)) - h)) / e;
  float k = h * 16.0, d = min(fract(k), 1.0 - fract(k)) / max(slope * 16.0 * 2.4 / u_res.y, 0.001);
  float major = step(4.5, mod(k + 0.5, 5.0));
  vec3 c = mix(u_b, u_b + (u_a - u_b) * 0.1, uv.y);
  c = mix(c, mix(u_a, u_accent, major), smoothstep(1.2 + major, 0.2, d) * (0.35 + 0.35 * major));
  gl_FragColor = vec4(c, 1.0);
}`,
  rain: NOISE + `
void main() {
  vec2 g = gl_FragCoord.xy, uv = g / u_res;
  float size = 9.0, rows = u_res.y / size;
  vec2 cell = floor(g / size), f = fract(g / size);
  float col = cell.x, speed = 3.0 + 9.0 * hash(vec2(col, 1.0)), len = 6.0 + 20.0 * hash(vec2(col, 2.0));
  float d = mod(u_time * speed + hash(vec2(col, 3.0)) * 300.0, rows + len + 20.0) - (rows - cell.y);
  float trail = step(0.0, d) * step(d, len) * (1.0 - d / len);
  vec2 bit = floor(f * vec2(3.0, 5.0));
  float on = step(0.45, hash(cell * 7.1 + bit + floor(u_time * (0.5 + 4.0 * hash(cell))) * 0.37));
  float glyph = on * step(0.12, f.x) * step(f.x, 0.88) * step(0.08, f.y) * step(f.y, 0.92);
  vec3 c = mix(u_b, u_a, 0.12 * uv.y);
  c += u_accent * glyph * trail * 0.55 + mix(u_accent, vec3(1.0), 0.6) * glyph * step(0.0, d) * step(d, 1.0) * 0.8;
  gl_FragColor = vec4(c, 1.0);
}`,
  synthwave: NOISE + STARS + `
void main() {
  vec2 uv = gl_FragCoord.xy / u_res;
  float ar = u_res.x / u_res.y, hz = 0.34;
  vec3 c;
  if (uv.y > hz) {
    float s = (uv.y - hz) / (1.0 - hz);
    c = mix(mix(u_b, u_a, 0.55), u_b, pow(s, 0.5));
    c += stars(vec2(uv.x * ar + u_time * 0.003, uv.y)) * smoothstep(0.05, 0.6, s) * 0.8;
    vec2 d = vec2((uv.x - 0.5) * ar, uv.y - hz - 0.17);
    float r = length(d), y = (uv.y - hz) / 0.39;
    float gap = step(fract(y * 13.0 - u_time * 0.35), clamp((0.5 - y) * 0.9, 0.0, 0.55));
    c += u_a * 0.35 * exp(-r * 4.5);
    c = mix(c, mix(u_a, u_accent, smoothstep(0.1, 0.95, y)), smoothstep(0.2, 0.197, r) * (1.0 - gap));
  } else {
    float g = hz - uv.y, z = 1.0 / max(g, 0.001);
    float x = (uv.x - 0.5) * ar * z * 1.6, zz = z * 0.5 + u_time * 1.2;
    float wx = min(1.5 * length(vec2(ar * z * 1.6 / u_res.x, (uv.x - 0.5) * ar * 1.6 / (g * g) / u_res.y)), 0.5);
    float wz = min(1.5 * 0.5 / (g * g) / u_res.y, 0.5);
    float lx = (1.0 - smoothstep(0.0, wx, min(fract(x), 1.0 - fract(x)))) * smoothstep(3.0, 9.0, 1.5 / wx); // gone where they'd crowd
    float lz = (1.0 - smoothstep(0.0, wz, min(fract(zz), 1.0 - fract(zz)))) * smoothstep(3.0, 9.0, 2.0 * g * g * u_res.y); // gone where they'd crowd
    c = mix(u_b, u_a, 0.08) * 0.8 + u_a * 0.45 * exp(-g * 18.0);
    c = mix(c, mix(u_a, vec3(1.0), 0.15), max(lx, lz) * smoothstep(0.01, 0.1, g));
    c = mix(c, mix(u_b, u_a, 0.6), exp(-g * 30.0) * 0.8);
  }
  gl_FragColor = vec4(c, 1.0);
}`,
};

export const TEMPLATE = `// Your own shader. You get u_time (seconds), u_res (pixels), u_seed (0-64,
// new each start) and the colors u_a, u_b (the background's two colors) and u_accent.
void main() {
  vec2 uv = gl_FragCoord.xy / u_res;
  vec3 c = mix(u_b, u_a, uv.y);
  c += u_accent * 0.15 * (0.5 + 0.5 * sin(uv.x * 6.0 + u_time));
  gl_FragColor = vec4(c, 1.0);
}`;

// vec is a CSS color (a theme's, so any CSS color) as the shader's 0–1 RGB; the canvas reads it, black if it can't.
const pen = document.createElement('canvas').getContext('2d');
const vec = css => {
  pen.fillStyle = '#000';
  pen.fillStyle = css || '#000';
  const m = pen.fillStyle.match(/[\d.]+/g), hex = pen.fillStyle.startsWith('#') && pen.fillStyle;
  return hex ? [1, 3, 5].map(i => parseInt(hex.slice(i, i + 2), 16) / 255) : m.slice(0, 3).map(v => v / 255);
};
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
  const t0 = performance.now(), from = Math.random() * 600; // seconds in: each start somewhere else
  gl.uniform1f(u('u_seed'), Math.random() * 64);
  const draw = now => {
    gl.uniform1f(time, still ? from : (from + (now - t0) / 1000) % 86400); // a day, so floats keep their precision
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
