<script setup lang="ts">
// The mascot drawn inline so its flame moves like a cartoon flame. The head
// stays still; above it the flame is cut into stacked bands, each nested in
// the one below. Every band sways a little from its own base, slightly later
// than the one below, so the bends add up: the tips swing furthest and
// follow through, like a flame in an animated film.
import raw from '../../public/mascot.svg?raw'

const path = (id: string) => raw.match(new RegExp(`id="${id}"[^>]* d="([^"]+)"`))![1]
const head = path('mascot')
const face = path('face')

const cx = 163 // the flame's centre line, in the logo's own coordinates
const dur = 2.4 // seconds for one full sway, left and back
const spline = '0.45 0 0.55 1' // ease in and out

// Bands bottom to top: base and top edge (the face starts at y=183),
// sway angle in degrees, vertical stretch, and how far behind the band below.
const bands = [
  { lo: 178, hi: 140, skew: 1.6, stretch: 1.015, lag: 0 },
  { lo: 140, hi: 100, skew: 2.6, stretch: 1.03, lag: 0.18 },
  { lo: 100, hi: 55, skew: 3.6, stretch: 1.05, lag: 0.36 },
  { lo: 55, hi: -40, skew: 5, stretch: 1.07, lag: 0.54 },
]

const piece = (clip: string) => `<path d="${head}" fill="#FF7900" fill-rule="evenodd" clip-path="url(#${clip})"/>`

// band i, with every band above it nested inside: pivot at its base, sway
// (skewX) and stretch (scale), then draw its slice of the flame.
function band(i: number): string {
  if (i === bands.length) return ''
  const b = bands[i]
  const begin = `-${b.lag}s`
  const sway = `<animateTransform attributeName="transform" type="skewX" dur="${dur}s" begin="${begin}" repeatCount="indefinite" calcMode="spline" keyTimes="0;0.25;0.5;0.75;1" keySplines="${spline};${spline};${spline};${spline}" values="0;${-b.skew};0;${b.skew};0"/>`
  const stretch = `<animateTransform attributeName="transform" type="scale" dur="${dur / 2}s" begin="${begin}" repeatCount="indefinite" calcMode="spline" keyTimes="0;0.5;1" keySplines="${spline};${spline}" values="1 1;1 ${b.stretch};1 1"/>`
  return `<g transform="translate(${cx} ${b.lo})"><g>${sway}<g>${stretch}<g transform="translate(${-cx} ${-b.lo})">${piece(`hg-band-${i}`)}${band(i + 1)}</g></g></g></g>`
}

const clips =
  `<clipPath id="hg-base" clipPathUnits="userSpaceOnUse"><rect x="-50" y="${bands[0].lo}" width="450" height="400"/></clipPath>` +
  // 0.6 of overlap so no hairline shows at a seam
  bands
    .map((b, i) => `<clipPath id="hg-band-${i}" clipPathUnits="userSpaceOnUse"><rect x="-80" y="${b.hi}" width="510" height="${b.lo - b.hi + 0.6}"/></clipPath>`)
    .join('')

const svg =
  `<defs>${clips}</defs>` +
  `<g transform="translate(30 30) scale(1.15)">` +
  `<path d="${face}" fill="#FFFFFF"/>` +
  piece('hg-base') +
  band(0) +
  `</g>`

// Embers: [left %, delay s, duration s, size px, drift px].
const embers = [
  [44, 0, 4.6, 4, -14],
  [56, 1.6, 5.2, 3, 12],
  [50, 3.1, 4.8, 4, -6],
]
</script>

<template>
  <div class="hero-mascot">
    <div class="glow" />
    <svg class="flame" viewBox="-12 -30 466 514" role="img" aria-label="hotgraft mascot" v-html="svg" />
    <span
      v-for="(e, i) in embers"
      :key="i"
      class="ember"
      :style="{
        left: e[0] + '%',
        animationDelay: e[1] + 's',
        animationDuration: e[2] + 's',
        width: e[3] + 'px',
        height: e[3] + 'px',
        '--drift': e[4] + 'px',
      }"
    />
  </div>
</template>

<style scoped>
.hero-mascot {
  position: relative;
  width: 250px;
  height: 276px;
}
@media (min-width: 960px) {
  .hero-mascot { width: 340px; height: 375px; }
}
.flame {
  position: relative;
  width: 100%;
  height: 100%;
  overflow: visible;
  filter: drop-shadow(0 14px 26px rgba(255, 98, 0, 0.3));
  animation: float 6s ease-in-out infinite;
}
.glow {
  position: absolute;
  inset: 14% 6% 2%;
  border-radius: 50%;
  background: radial-gradient(circle at 50% 60%, rgba(255, 110, 0, 0.5), rgba(255, 160, 40, 0.14) 55%, transparent 72%);
  filter: blur(42px);
  animation: breathe 4.8s ease-in-out infinite;
}
.ember {
  position: absolute;
  top: 18%;
  border-radius: 50%;
  background: radial-gradient(circle, #ffe3a0, #ff8a00 60%, transparent 72%);
  opacity: 0;
  pointer-events: none;
  animation-name: rise;
  animation-timing-function: ease-out;
  animation-iteration-count: infinite;
}
@keyframes float {
  0%, 100% { transform: translateY(0); }
  50% { transform: translateY(-8px); }
}
@keyframes breathe {
  0%, 100% { opacity: 0.8; transform: scale(1); }
  50% { opacity: 0.95; transform: scale(1.04); }
}
@keyframes rise {
  0% { opacity: 0; transform: translate(0, 0) scale(1); }
  15% { opacity: 0.7; }
  100% { opacity: 0; transform: translate(var(--drift), -90px) scale(0.3); }
}
@media (prefers-reduced-motion: reduce) {
  .flame, .glow { animation: none; }
  .ember { display: none; }
}
</style>
