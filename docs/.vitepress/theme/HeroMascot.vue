<script setup lang="ts">
// The mascot drawn inline so its head burns. Behind the head, three copies
// of its flame shape (deep red, orange, yellow-white) are pushed around by
// noise that scrolls upward, the way heat rises, so their edges lick and
// tear like fire. The head flickers and sways from its base, and embers
// and a pulsing glow rise from it.
import raw from '../../public/mascot.svg?raw'

const path = (id: string) => raw.match(new RegExp(`id="${id}"[^>]* d="([^"]+)"`))![1]
const head = path('mascot')
const face = path('face')
const place = 'translate(30 30) scale(1.15)'

// Embers: [left %, delay s, duration s, size px, drift px, hue].
const embers = Array.from({ length: 16 }, (_, i) => {
  const r = (n: number) => ((i * 9301 + n * 49297) % 233280) / 233280
  return [
    30 + r(1) * 42,
    r(2) * 4.5,
    2.6 + r(3) * 2.4,
    2 + Math.round(r(4) * 5),
    -30 + r(5) * 60,
    r(6) > 0.6 ? 'hot' : r(6) > 0.25 ? 'warm' : 'red',
  ] as const
})
</script>

<template>
  <div class="hero-mascot">
    <div class="glow" />
    <div class="glow core" />
    <svg class="flame" viewBox="-30 -90 500 590" role="img" aria-label="hotgraft mascot">
      <defs>
        <!-- Rising noise: the turbulence is scrolled up, then bends the shape. -->
        <filter id="hg-fire-1" x="-25%" y="-45%" width="150%" height="170%">
          <feTurbulence type="fractalNoise" baseFrequency="0.011 0.028" numOctaves="3" seed="2" stitchTiles="stitch" result="n" />
          <feOffset in="n" dy="0" result="m">
            <animate attributeName="dy" from="0" to="-600" dur="5s" repeatCount="indefinite" />
          </feOffset>
          <feDisplacementMap in="SourceGraphic" in2="m" scale="48" xChannelSelector="R" yChannelSelector="G" />
          <feGaussianBlur stdDeviation="4" />
        </filter>
        <filter id="hg-fire-2" x="-25%" y="-45%" width="150%" height="170%">
          <feTurbulence type="fractalNoise" baseFrequency="0.016 0.04" numOctaves="3" seed="7" stitchTiles="stitch" result="n" />
          <feOffset in="n" dy="0" result="m">
            <animate attributeName="dy" from="0" to="-600" dur="3.6s" repeatCount="indefinite" />
          </feOffset>
          <feDisplacementMap in="SourceGraphic" in2="m" scale="34" xChannelSelector="R" yChannelSelector="G" />
          <feGaussianBlur stdDeviation="2" />
        </filter>
        <filter id="hg-fire-3" x="-25%" y="-45%" width="150%" height="170%">
          <feTurbulence type="fractalNoise" baseFrequency="0.022 0.055" numOctaves="2" seed="13" stitchTiles="stitch" result="n" />
          <feOffset in="n" dy="0" result="m">
            <animate attributeName="dy" from="0" to="-600" dur="2.8s" repeatCount="indefinite" />
          </feOffset>
          <feDisplacementMap in="SourceGraphic" in2="m" scale="22" xChannelSelector="R" yChannelSelector="G" />
          <feGaussianBlur stdDeviation="1" />
        </filter>
        <linearGradient id="hg-fire-red" x1="0" y1="1" x2="0" y2="0">
          <stop offset="0" stop-color="#ff3d00" />
          <stop offset="0.6" stop-color="#ff5a00" />
          <stop offset="1" stop-color="#d81e00" stop-opacity="0.15" />
        </linearGradient>
        <linearGradient id="hg-fire-orange" x1="0" y1="1" x2="0" y2="0">
          <stop offset="0" stop-color="#ffb020" />
          <stop offset="0.55" stop-color="#ff8a00" />
          <stop offset="1" stop-color="#ff5a00" stop-opacity="0.3" />
        </linearGradient>
        <linearGradient id="hg-fire-yellow" x1="0" y1="1" x2="0" y2="0">
          <stop offset="0" stop-color="#fff3b0" />
          <stop offset="0.5" stop-color="#ffd24d" />
          <stop offset="1" stop-color="#ffb020" stop-opacity="0.2" />
        </linearGradient>
        <radialGradient id="hg-head-heat" cx="0.5" cy="0.85" r="0.8">
          <stop offset="0" stop-color="#ffcf4d" stop-opacity="0.3" />
          <stop offset="1" stop-color="#ffcf4d" stop-opacity="0" />
        </radialGradient>
      </defs>

      <g class="tongue red" filter="url(#hg-fire-1)">
        <path :d="head" :transform="place" fill="url(#hg-fire-red)" />
      </g>
      <g class="tongue orange" filter="url(#hg-fire-2)">
        <path :d="head" :transform="place" fill="url(#hg-fire-orange)" />
      </g>
      <g class="tongue yellow" filter="url(#hg-fire-3)">
        <path :d="head" :transform="place" fill="url(#hg-fire-yellow)" />
      </g>

      <g class="head">
        <path :d="face" :transform="place" fill="#FFFFFF" />
        <path :d="head" :transform="place" fill="#FF7900" fill-rule="evenodd" />
        <path class="heat" :d="head" :transform="place" fill="url(#hg-head-heat)" fill-rule="evenodd" />
      </g>
    </svg>
    <span
      v-for="(e, i) in embers"
      :key="i"
      class="ember"
      :class="e[5]"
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
  height: 295px;
}
@media (min-width: 960px) {
  .hero-mascot { width: 340px; height: 400px; }
}
.flame {
  position: relative;
  width: 100%;
  height: 100%;
  overflow: visible;
  animation: float 6s ease-in-out infinite;
}
.flame g {
  transform-box: fill-box;
  transform-origin: 50% 100%;
}

/* The head sways from its base and its heat flickers. */
.head {
  animation: sway 2.6s ease-in-out infinite;
  filter: drop-shadow(0 0 18px rgba(255, 110, 0, 0.55));
}
.heat {
  mix-blend-mode: screen;
  animation: heat 0.9s steps(1) infinite, heat-fade 2.2s ease-in-out infinite;
}

/* Tongues of fire, each licking upward at its own pace. */
.tongue.red { opacity: 0.55; animation: lick-red 1.7s ease-in-out infinite; }
.tongue.orange { opacity: 0.8; animation: lick-orange 1.15s ease-in-out infinite; }
.tongue.yellow { opacity: 0.75; animation: lick-yellow 0.8s ease-in-out infinite; mix-blend-mode: screen; }

/* Light thrown on the page */
.glow {
  position: absolute;
  inset: 10% 2% 0;
  border-radius: 50%;
  background: radial-gradient(circle at 50% 60%, rgba(255, 98, 0, 0.6), rgba(255, 150, 30, 0.18) 55%, transparent 72%);
  filter: blur(42px);
  animation: flicker 2.3s linear infinite;
}
.glow.core {
  inset: 35% 22% 10%;
  background: radial-gradient(circle, rgba(255, 210, 90, 0.55), transparent 70%);
  filter: blur(28px);
  animation: flicker 1.3s linear infinite reverse;
}

/* Embers rise, drift, cool and fade. */
.ember {
  position: absolute;
  bottom: 50%;
  border-radius: 50%;
  opacity: 0;
  pointer-events: none;
  animation-name: rise;
  animation-timing-function: cubic-bezier(0.3, 0.6, 0.5, 1);
  animation-iteration-count: infinite;
  z-index: 2;
}
.ember.hot { background: radial-gradient(circle, #fffbe0, #ffd24d 50%, transparent 72%); box-shadow: 0 0 8px 2px rgba(255, 210, 77, 0.6); }
.ember.warm { background: radial-gradient(circle, #ffd27a, #ff7900 60%, transparent 72%); box-shadow: 0 0 6px 1px rgba(255, 121, 0, 0.5); }
.ember.red { background: radial-gradient(circle, #ff8a3d, #e03000 60%, transparent 72%); }

@keyframes float {
  0%, 100% { transform: translateY(0); }
  50% { transform: translateY(-10px); }
}
@keyframes sway {
  0%, 100% { transform: skewX(0deg) scale(1, 1); }
  20% { transform: skewX(-1.8deg) scale(0.994, 1.018); }
  45% { transform: skewX(0.6deg) scale(1.004, 0.996); }
  70% { transform: skewX(1.8deg) scale(0.995, 1.022); }
  85% { transform: skewX(-0.6deg) scale(1.002, 1.006); }
}
@keyframes lick-red {
  0%, 100% { transform: scale(1.1, 1.16) skewX(0deg); }
  25% { transform: scale(1.07, 1.28) skewX(-4deg); }
  55% { transform: scale(1.12, 1.12) skewX(3deg); }
  80% { transform: scale(1.08, 1.24) skewX(4deg); }
}
@keyframes lick-orange {
  0%, 100% { transform: scale(1.05, 1.08) skewX(1deg); }
  35% { transform: scale(1.03, 1.17) skewX(-3deg); }
  65% { transform: scale(1.06, 1.06) skewX(2.5deg); }
}
@keyframes lick-yellow {
  0%, 100% { transform: scale(0.92, 0.96) translateY(-2%) skewX(-1deg); }
  50% { transform: scale(0.9, 1.06) translateY(-4%) skewX(2deg); }
}
@keyframes heat {
  0% { opacity: 0.9; }
  20% { opacity: 0.6; }
  35% { opacity: 1; }
  60% { opacity: 0.7; }
  80% { opacity: 0.95; }
}
@keyframes heat-fade {
  0%, 100% { filter: brightness(1); }
  50% { filter: brightness(1.25); }
}
@keyframes flicker {
  0%, 100% { opacity: 0.8; transform: scale(1); }
  12% { opacity: 1; transform: scale(1.05); }
  25% { opacity: 0.7; transform: scale(0.98); }
  40% { opacity: 0.95; transform: scale(1.04); }
  55% { opacity: 0.75; transform: scale(1); }
  70% { opacity: 1; transform: scale(1.06); }
  85% { opacity: 0.85; transform: scale(1.01); }
}
@keyframes rise {
  0% { opacity: 0; transform: translate(0, 0) scale(1); }
  10% { opacity: 1; }
  50% { transform: translate(calc(var(--drift) * 0.4), -110px) scale(0.8); }
  100% { opacity: 0; transform: translate(var(--drift), -230px) scale(0.2); }
}
@media (prefers-reduced-motion: reduce) {
  .flame, .flame g, .glow, .heat { animation: none; }
  .tongue, .ember { display: none; }
}
</style>
