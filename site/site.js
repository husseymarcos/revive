// The page is complete without this file: it only adds the Copy button and the fun.
const $ = (s, root = document) => root.querySelector(s), $$ = (s, root = document) => [...root.querySelectorAll(s)];
const calm = matchMedia('(prefers-reduced-motion: reduce)');
const SPRING = 'cubic-bezier(.34,1.56,.64,1)', OUT = 'cubic-bezier(.23,1,.32,1)';

// One trick at a time per element, so waving the pointer around can't pile them up.
const busy = new WeakMap();
function play(el, frames, options) {
  if (!el || calm.matches || busy.get(el)?.playState === 'running') return;
  const a = el.animate(frames, { duration: 600, easing: 'ease-in-out', fill: 'backwards', ...options });
  busy.set(el, a);
  return a;
}
const squash = (el, delay = 0) => play(el, [
  { transform: 'none' }, { transform: 'scale(1.14,.84)', offset: .25 }, { transform: 'scale(.93,1.1)', offset: .55 },
  { transform: 'scale(1.03,.97)', offset: .8 }, { transform: 'none' }], { delay, duration: 520 });
const hop = (el, delay = 0) => play(el, [
  { transform: 'scale(1.12,.86)', offset: .15 }, { transform: 'translateY(-26%) scale(.95,1.07) rotate(-6deg)', offset: .45 },
  { transform: 'scale(1.1,.88)', offset: .75 }, { transform: 'none' }], { delay, duration: 640 });
const wiggle = (el, delay = 0) => play(el, [0, -13, 11, -8, 5, 0].map(d => ({ transform: `rotate(${d}deg)` })), { delay, duration: 560 });
const stamp = (el, delay = 0) => play(el, [{ transform: 'scale(.3) rotate(-60deg)' }, { transform: 'none' }], { delay, duration: 480, easing: SPRING });
const drop = (el, delay = 0) => play(el, [
  { transform: 'translateY(-46%) rotate(-16deg)', easing: 'cubic-bezier(.5,0,.9,.6)' }, { transform: 'none', offset: .45 },
  { transform: 'scale(1.16,.8)', offset: .58 }, { transform: 'scale(.96,1.06)', offset: .8 }, { transform: 'none' }], { delay, duration: 640 });

// The ghost leaves, and comes back.
function comeBack(ghost) {
  play(ghost, [
    { transform: 'none' }, { transform: 'translateY(-4%) scale(.97,1.05)', offset: .1, easing: 'cubic-bezier(.6,0,.9,.4)' },
    { transform: 'translateY(112%)', offset: .27 }, { transform: 'translateY(112%)', offset: .58, easing: OUT },
    { transform: 'translateY(-7%) scale(.95,1.07)', offset: .78 }, { transform: 'scale(1.05,.95)', offset: .9 }, { transform: 'none' }], { duration: 1900 });
}
const ghosts = $$('.ghost');
ghosts[1].addEventListener('click', () => comeBack(ghosts[1]));

// The one at the top throws his helmet, flips under it, and catches it.
const body = $('.body', ghosts[0]), helmet = $('.helmet', ghosts[0]);
function flip() {
  if (!play(body, [
    { transform: 'none' }, { transform: 'translateY(7%) rotate(0deg) scale(1.1,.86)', offset: .13, easing: OUT },
    { transform: 'translateY(-7%) rotate(0deg) scale(.94,1.06)', offset: .26 }, { transform: 'translateY(-5%) rotate(-360deg) scale(1,1)', offset: .66 },
    { transform: 'translateY(0%) rotate(-360deg) scale(1,1)', offset: .74 }, { transform: 'translateY(7%) rotate(-360deg) scale(1.1,.87)', offset: .82 },
    { transform: 'translateY(0%) rotate(-360deg) scale(.97,1.04)', offset: .92 }, { transform: 'translateY(0%) rotate(-360deg) scale(1,1)' }], { duration: 1500 })) return;
  play(helmet, [
    { transform: 'none' }, { transform: 'translateY(11%) rotate(0deg)', offset: .13, easing: OUT },
    { transform: 'translateY(-72%) rotate(14deg)', offset: .46, easing: 'cubic-bezier(.5,0,.9,.6)' }, { transform: 'translateY(0%) rotate(0deg)', offset: .74 },
    { transform: 'translateY(11%) rotate(0deg)', offset: .82 }, { transform: 'translateY(-4%) rotate(3deg)', offset: .92 }, { transform: 'none' }], { duration: 1500 });
}
const tip = () => play(helmet, [{ transform: 'rotate(0deg)' }, { transform: 'rotate(17deg)', offset: .35 }, { transform: 'rotate(17deg)', offset: .6 }, { transform: 'rotate(-2deg)', offset: .85 }, { transform: 'rotate(0deg)' }], { duration: 900 });
ghosts[0].addEventListener('click', flip);

// It leans towards the pointer, on a loose spring.
if (matchMedia('(hover: hover) and (pointer: fine)').matches) {
  const [ghost] = ghosts;
  let want = 0, at = 0, speed = 0, frame = 0;
  const step = () => {
    speed = (speed + (want - at) * .06) * .86;
    at += speed;
    ghost.style.rotate = `${at.toFixed(2)}deg`;
    frame = Math.abs(want - at) + Math.abs(speed) > .02 ? requestAnimationFrame(step) : 0;
  };
  addEventListener('pointermove', e => {
    if (calm.matches || scrollY > innerHeight) return;
    const box = ghost.parentElement.getBoundingClientRect();
    want = Math.max(-7, Math.min(7, (e.clientX - box.left - box.width / 2) / 60));
    frame ||= requestAnimationFrame(step);
  }, { passive: true });
}

// A parcel hops from the backup, through the check, into the app.
function deliver(trip, delay = 0) {
  const stops = $$('li:not(.parcel)', trip), x = stops.map(li => li.offsetLeft + li.offsetWidth / 2);
  const at = (px, y, more) => ({ transform: `translate(${px}px,${y}px)`, opacity: 1, ...more });
  const a = play($('.parcel', trip), [
    at(x[0], 0, { opacity: 0 }), at(x[0], 0, { offset: .08 }), at((x[0] + x[1]) / 2, -34, { offset: .27 }), at(x[1], 0, { offset: .45 }),
    at(x[1], 0, { offset: .55 }), at((x[1] + x[2]) / 2, -34, { offset: .74 }), at(x[2], 4, { offset: .93 }), at(x[2], 14, { opacity: 0 })], { delay, duration: 1700 });
  if (!a) return;
  const icons = stops.map(li => $('svg', li));
  squash(icons[0], delay); squash(icons[1], delay + 740); hop(icons[2], delay + 1560);
}

// Terminal lines appear in turn; what you type is typed.
function type(pre, delay = 0) {
  let t = delay;
  for (const line of $$('.ln', pre)) {
    const typed = $('i ~ b', line) || (/\]: /.test(line.textContent) && $('em', line));
    play(line, [{ opacity: 0 }, { opacity: 1 }], { delay: t, duration: 80 });
    t += 90;
    if (!typed) continue;
    const n = typed.textContent.length, long = Math.max(160, n * 28);
    play(typed, [{ clipPath: 'inset(0 100% 0 0)' }, { clipPath: 'inset(0 0 0 0)' }], { delay: t + 120, duration: long, easing: `steps(${n})` });
    t += long + 240;
  }
}

const steps = [
  li => hop($('svg', li)), li => play($('.art', li), [{ transform: 'none' }, { transform: 'translateY(-16px)' }, { transform: 'translateY(4px)' }, { transform: 'none' }], { duration: 760 }),
  li => drop($('svg', li)), li => { play($('.lid', li), [0, 38, 34, 38, 0, 5, 0].map(d => ({ transform: `rotate(${d}deg)` })), { duration: 820 }); squash($('svg', li), 480); }];

const stories = {
  '.rack': rack => $$('em svg', rack).forEach((s, i) => stamp(s, 350 + i * 220)),
  '.how ol': ol => $$('li', ol).forEach((li, i) => setTimeout(steps[i], 500 + i * 620, li)),
  '.stack': stack => $$('li', stack).forEach((li, i) => { // the new one lands and pushes the rest down
    play(li, [i ? { transform: 'translateY(-66px)' } : { transform: 'translateY(-26px) rotate(-3deg)', opacity: 0 }, { transform: 'none', opacity: 1 }], { delay: 420 + (2 - i) * 70, duration: 620, easing: SPRING });
    if (i < 2) stamp($('svg', li), 900 + i * 120); else wiggle($('svg', li), 1050);
  }),
  '.trip': trip => deliver(trip, 500),
  '.screen': pre => type(pre, 350),
  '.term pre': pre => type(pre, 350),
  '.need .rows': ul => $$('svg', ul).forEach((s, i) => hop(s, 400 + i * 130)),
  '.fit ul': ul => $$('svg', ul).forEach((s, i) => drop(s, 300 + i * 120)),
  '.limits .rows': ul => $$('svg', ul).forEach((s, i) => wiggle(s, 400 + i * 160)),
};
const told = new Map();
const watcher = new IntersectionObserver(entries => entries.forEach(e => {
  if (!e.isIntersecting) return;
  watcher.unobserve(e.target);
  told.get(e.target)(e.target);
}), { rootMargin: '0px 0px -12% 0px', threshold: .2 });
const tell = (el, story) => { told.set(el, story); watcher.observe(el); };
for (const [s, story] of Object.entries(stories)) tell($(s), story);
tell(ghosts[1], g => setTimeout(comeBack, 700, g));

// Tiles below the first screen rise a little as they arrive. They are never hidden.
const rise = new IntersectionObserver(entries => entries.forEach(e => {
  if (!e.isIntersecting) return;
  rise.unobserve(e.target);
  play(e.target, [{ transform: 'translateY(56px) scale(.97)' }, { transform: 'none' }], { duration: 720, easing: 'cubic-bezier(.3,1.3,.5,1)' });
}));
$$('.puff').filter(t => t.getBoundingClientRect().top > innerHeight).forEach(t => rise.observe(t));

// Everything can be played again: hover it, or tap it.
const again = (els, trick) => els.forEach((el, i) => {
  el.addEventListener('pointerenter', e => e.pointerType === 'mouse' && trick(el, i));
  el.addEventListener('click', () => trick(el, i));
});
again($$('.how li'), (li, i) => steps[i](li));
again($$('.rack li'), li => { hop($('.o', li)); stamp($('em svg', li)); });
again($$('.stack li'), (li, i) => (i < 2 ? stamp : wiggle)($('svg', li)));
again($$('.trip'), trip => deliver(trip));
again($$('.need li, .fit li'), li => hop($('svg', li)));
again($$('.limits li'), li => wiggle($('svg', li)));

const copy = $('#copy'), install = $('#install');
let reset;
copy.addEventListener('click', async () => {
  try {
    await navigator.clipboard.writeText(install.textContent);
    copy.textContent = 'Copied';
    squash(copy);
    tip();
  } catch { // no clipboard here: select it, so Ctrl+C works
    getSelection().selectAllChildren(install);
    copy.textContent = 'Selected';
  }
  clearTimeout(reset);
  reset = setTimeout(() => { copy.textContent = 'Copy'; }, 1600);
});
