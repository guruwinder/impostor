const $ = id => document.getElementById(id);
const el = (tag, text, cls) => {
  const node = document.createElement(tag);
  if (text !== undefined) node.textContent = text; // names and lines are never HTML
  if (cls) node.className = cls;
  return node;
};

// A face for each personality, and one for the person.
const eyes = '<circle cx="23" cy="28" r="4"/><circle cx="41" cy="28" r="4"/>';
const looks = {
  Ada: ['#4fd6c2', `${eyes}<g fill="none" stroke="#1d1230" stroke-width="2.5"><circle cx="41" cy="28" r="9"/><path d="M48 34l5 14"/></g><path d="M24 43q8 5 15 0" fill="none" stroke="#1d1230" stroke-width="3"/>`],
  Bruno: ['#ff8066', `${eyes}<path d="M15 17l15 7M49 17l-15 7" stroke="#1d1230" stroke-width="4"/><path d="M22 46q10-12 20 0z"/>`],
  Cleo: ['#b9a2ff', `${eyes}<path d="M16 27h14M34 27h14" stroke="#1d1230" stroke-width="4"/><path d="M15 17q8-7 15-1" fill="none" stroke="#1d1230" stroke-width="3"/><path d="M24 44l17-3" stroke="#1d1230" stroke-width="3"/>`],
  Dev: ['#ffd24a', `<path d="M17 29q6-9 12 0M35 29q6-9 12 0" fill="none" stroke="#1d1230" stroke-width="3.5"/><path d="M17 38h30q-3 16-15 16T17 38z"/><path d="M27 51q5-7 11 0z" fill="#ff5f8f"/>`],
  Esme: ['#f27bff', `<circle cx="23" cy="28" r="6"/><circle cx="41" cy="28" r="6"/><path d="M14 18l5 4M18 14l4 5M50 18l-5 4M46 14l-4 5" stroke="#1d1230" stroke-width="2.5"/><ellipse cx="32" cy="46" rx="6" ry="7"/>`],
  Finn: ['#5fa8ff', `<path d="M13 24h38v5q-2 8-9 8-7 0-9-8h-2q-2 8-9 8-7 0-9-8z"/><path d="M23 45q10 7 19-2" fill="none" stroke="#1d1230" stroke-width="3.5"/>`],
  Gus: ['#cfa77e', `${eyes}<path d="M14 21q8-5 15 0M35 21q8-5 15 0" fill="none" stroke="#fff" stroke-width="5"/><path d="M16 43q8-8 16-2 8-6 16 2-8 5-16 1-8 4-16-1z" fill="#fff"/>`],
  Hana: ['#74dc82', `<path d="M17 28q6 6 12 0M35 28q6 6 12 0" fill="none" stroke="#1d1230" stroke-width="3.5"/><path d="M23 42q9 8 18 0" fill="none" stroke="#1d1230" stroke-width="3.5"/><circle cx="15" cy="38" r="4" fill="#ff8fb0"/><circle cx="49" cy="38" r="4" fill="#ff8fb0"/>`],
  you: ['#ff9ecf', `${eyes}<path d="M21 41q11 11 22 0" fill="none" stroke="#1d1230" stroke-width="3.5"/>`],
};
// Friends share a face and differ in colour.
const tints = ['#8fd6ff', '#c6e86b', '#ffb26b', '#e3a7ff', '#ff7575', '#ffe9a8', '#9ff0e0', '#a9afff'];
let friends = [];
const look = name => looks[name] || (friends.includes(name) ? [tints[friends.indexOf(name) % tints.length], looks.you[1]] : looks.you);
const face = name => `<svg viewBox="0 0 64 64" aria-hidden="true" fill="#1d1230"><rect width="64" height="64" fill="${look(name)[0]}"/>${look(name)[1]}</svg>`;

const title = document.title;
let state;                 // the last the server sent
let invite, call, joining; // the Stream call
let joinSides = () => {};
let gain;                  // between the mic and the call: 0 unless it is our turn
let micLevel = () => 0;
let jumping = false;       // Jump in was pressed and the game has not asked yet
let edited = false;        // the person typed, so heard words no longer replace theirs
let askID = 0, asked = 0;  // the question shown, and when it arrived
let sizeFrom = 0;          // the table size the server last sent
let shownGame = 0, shownPhase = '', typedAt = 0, sending = 0, problemFrom = '';
const seats = new Map();   // name -> its card
const voices = new Map();  // user on the call -> {audio, level()}

async function post(path, body) {
  const res = await fetch(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body || {}),
  });
  if (!res.ok) throw new Error((await res.text()).trim());
  return res;
}
const send = (path, body) => post(path, body).then(
  () => { $('problem').textContent = ''; },
  error => { $('problem').textContent = error.message; jumping = false; render(); });

let audio; // the one AudioContext
function meter(stream) {
  const analyser = audio.createAnalyser();
  analyser.fftSize = 512;
  audio.createMediaStreamSource(stream).connect(analyser);
  const samples = new Float32Array(analyser.fftSize);
  return () => {
    analyser.getFloatTimeDomainData(samples);
    return Math.min(1, Math.sqrt(samples.reduce((sum, x) => sum + x * x, 0) / samples.length) * 6);
  };
}

// chime calls back somebody who has looked away.
function chime() {
  if (audio?.state !== 'running') return;
  [660, 880].forEach((pitch, i) => {
    const tone = audio.createOscillator(), volume = audio.createGain(), at = audio.currentTime + i * 0.16;
    tone.frequency.value = pitch;
    volume.gain.setValueAtTime(0.18, at);
    volume.gain.exponentialRampToValueAtTime(0.001, at + 0.3);
    tone.connect(volume).connect(audio.destination);
    tone.start(at);
    tone.stop(at + 0.3);
  });
}

async function joinCall() {
  const { StreamVideoClient } = await import('https://esm.sh/@stream-io/video-client@1.69.0');
  const client = new StreamVideoClient({ apiKey: invite.apiKey, token: invite.token, user: { id: invite.userId, name: state.you || $('name').value.trim() },
    tokenProvider: async () => (await (await post('api/join')).json()).token }); // tokens last an hour
  call = client.call(invite.callType, invite.callId);
  await call.camera.disable();
  gain = audio.createGain();
  gain.gain.value = 0;
  call.microphone.registerFilter(input => {
    const source = audio.createMediaStreamSource(input);
    const output = audio.createMediaStreamDestination();
    source.connect(gain).connect(output);
    micLevel = meter(input);
    // Exact silence can stop the audio packets, and then the transcriber waits
    // for a sentence that has ended. A hiss too faint to hear keeps them coming.
    const hiss = audio.createBufferSource();
    hiss.buffer = audio.createBuffer(1, audio.sampleRate, audio.sampleRate);
    const samples = hiss.buffer.getChannelData(0);
    for (let i = 0; i < samples.length; i++) samples[i] = (Math.random() - 0.5) * 0.004;
    hiss.loop = true;
    hiss.connect(output);
    hiss.start();
    audio.resume();
    return { output: output.stream, stop: () => { source.disconnect(); hiss.stop(); } };
  });
  await call.join();
  const bound = new Set();
  const listenTo = on => on.state.remoteParticipants$.subscribe(people => {
    for (const { sessionId, userId } of people) {
      // People are on every call but only talk on the first.
      if (bound.has(sessionId) || userId === invite.userId || userId === 'ai-scribe' || on !== call && !userId.startsWith('ai-')) continue;
      bound.add(sessionId);
      const player = document.createElement('audio');
      player.dataset.user = userId;
      $('audio').append(player);
      on.bindAudioElement(player, sessionId);
      voices.set(userId, { audio: player, stream: null, level: () => 0 });
    }
    render();
  });
  listenTo(call);
  // Each AI player has a call of its own, which is only listened to, and only
  // once a game has that many of them.
  const sides = [];
  joinSides = count => {
    for (const id of invite.sideIds.slice(sides.length, count)) {
      const side = client.call(invite.callType, id);
      sides.push(side);
      (async () => {
        await side.camera.disable();
        await side.microphone.disable();
        await side.join();
        listenTo(side);
      })().catch(error => console.error(error)); // their lines are still captioned
    }
  };
  addEventListener('pagehide', () => [call, ...sides].forEach(on => on.leave().catch(() => {})));
  try {
    await call.microphone.enable();
    $('status').dataset.call = '';
  } catch {
    $('status').dataset.call = 'No mic, so type your words. You will still hear the others.';
  }
  render();
}

// enterCall needs a click the first time, for the browser to let sound play.
function enterCall() {
  audio ||= new AudioContext();
  audio.resume();
  joining ||= joinCall().catch(error => {
    console.error(error);
    $('status').dataset.call = 'No sound this time: read the captions and type your words.';
    render();
  });
}

const talking = () => !!state && (jumping || state.ask?.kind === 'talk');
const calledOut = s => s.ask?.kind === 'talk' && !s.ask.jumped;
// Typing keeps a turn open until 30 seconds after the last key, as on the server.
const since = at => Math.floor((Date.now() - at) / 1000);
const secondsLeft = ask => Math.max(0, ask.seconds - since(asked), edited ? 30 - since(typedAt) : 0);
const micOpen = () => talking() || state?.ask?.kind === 'clue';

const big = () => state.seats.length > 6; // as on the server

function seatCard(seat, slot) {
  const card = el('div', undefined, 'seat' + (seat.you ? ' me' : ''));
  card.style.setProperty('--slot', slot);
  card.style.setProperty('--c', look(seat.you ? 'you' : seat.name)[0]);
  const portrait = el('div', undefined, 'face');
  portrait.innerHTML = face(seat.you ? 'you' : seat.name); // a constant drawing
  const clues = el('ul', undefined, 'clues');
  clues.append(...(big() ? [el('li')] : [el('li'), el('li')]));
  const badge = el('p', undefined, 'badge');
  const vote = el('p', undefined, 'vote');
  card.append(portrait, el('h3', seat.you ? `${seat.name} (you)` : seat.name), el('span', seat.you ? '' : seat.style, 'style'), el('span', seat.model, 'model'), badge, clues, vote);
  $('table').append(card);
  return { card, clues, badge, vote, slot, user: seat.user };
}

function renderSeats(s) {
  if (shownGame !== s.game) {
    shownGame = s.game;
    friends = s.seats.filter(seat => seat.user && !seat.you).map(seat => seat.name);
    seats.forEach(x => x.card.remove());
    seats.clear();
    // Somebody watching sees the fifth player where their own seat would be.
    const slots = big() ? ['a', 'b', 'c', 'd', 'e', 'f', 'g', 'h', 'me'] : ['a', 'b', 'c', 'd', 'me'];
    $('table').classList.toggle('big', big());
    s.seats.forEach(seat => seats.set(seat.name, seatCard(seat, seat.you ? 'me' : slots.shift())));
    $('notes').open = false;
  }
  for (const seat of s.seats) {
    const { card, clues, badge, vote } = seats.get(seat.name);
    while (clues.children.length < seat.clues.length) clues.append(el('li'));
    [...clues.children].forEach((li, i) => {
      li.textContent = seat.clues[i] ?? `clue ${i + 1}`;
      li.className = seat.clues[i] ? '' : 'empty';
    });
    const speaking = s.speaker === seat.name && s.doing === 'speaking';
    const mine = seat.you && (talking() || !!s.ask);
    const named = s.phase === 'argument' && s.line?.at?.includes(seat.name);
    const last = s.rounds?.at(-1);
    const gone = s.rounds?.some(r => r.out === seat.name) && s.result?.impostor !== seat.name;
    const mineNow = last?.votes.find(v => v.from === seat.name);
    vote.textContent = mineNow ? (mineNow.to ? `🗳 voted for ${mineNow.to === s.you ? 'you' : mineNow.to}` : '🗳 did not vote') : '';
    const votes = (s.result || s.phase === 'out') && last?.votes.filter(v => v.to === seat.name).length;
    let text = '';
    if (s.result) {
      text = seat.name === s.result.impostor ? '🎭 impostor' : gone ? '✗ out' : '';
      text += votes ? `${text ? ' · ' : ''}${votes} vote${votes > 1 ? 's' : ''}` : '';
    } else if (mine) text = talking() ? '🎙 your floor' : '👉 your turn';
    else if (s.speaker === seat.name && seat.user) text = s.phase === 'argument' ? '🎙 has the floor' : '👉 their turn';
    else if (speaking) text = '🔊 speaking';
    else if (s.speaker === seat.name && s.doing === 'thinking') text = '💭 thinking';
    else if (named) text = '⚠ called out';
    else if (gone) text = '✗ out';
    else if (s.voted?.includes(seat.name)) text = '✓ voted';
    else if (s.accused === seat.name) text = '✗ voted out';
    if (votes && !s.result) text += `${text ? ' · ' : ''}${votes} vote${votes > 1 ? 's' : ''}`;
    badge.textContent = text;
    card.classList.toggle('active', !s.result && (mine || speaking || (s.speaker === seat.name && !talking())));
    card.classList.toggle('gone', !!gone);
    card.classList.toggle('named', !s.result && !!named);
    card.classList.toggle('unmasked', s.result?.impostor === seat.name);
  }
}

function bubble(s) {
  let from = '', who = '', line = '', at = '', cls = '';
  const thinking = s.doing === 'thinking' && s.speaker;
  if (talking()) {
    from = s.you;
    who = 'You have the floor';
    line = s.ask?.draft || 'Speak now…';
    cls = s.ask?.draft ? '' : 'quiet';
    const accuser = calledOut(s) && s.history.findLast(l => l.at?.includes(s.you));
    if (accuser) at = `${accuser.seat} said: “${accuser.text}”`;
  } else if (s.ask?.kind === 'clue') {
    from = s.you;
    who = 'Your clue';
    line = s.ask.draft || 'Say 1 to 3 words';
    cls = s.ask.draft ? 'clue' : 'quiet';
  } else if (s.phase === 'out') {
    const left = s.seats.length - s.rounds.filter(r => r.out).length;
    who = s.accused ? `${s.accused === s.you ? 'You are' : `${s.accused} is`} out` : 'A tie';
    line = s.accused ? `${s.accused === s.you ? 'You were' : `${s.accused} was`} NOT the impostor!` : 'Nobody is out. The impostor is still here!';
    at = `${left} players left. One more clue each, then argue and vote again.`;
  } else if (s.phase === 'vote') {
    who = s.rounds?.length ? `Vote number ${s.rounds.length + 1}` : 'Time to vote';
    line = 'Who is the impostor?';
  } else if (s.seats.some(seat => seat.user && !seat.you && seat.name === s.speaker) && s.line?.seat !== s.speaker) {
    from = s.speaker;
    who = s.speaker;
    line = s.phase === 'argument' ? 'has the floor…' : 'is giving a clue…';
    cls = 'quiet';
  } else if (s.line) {
    from = s.line.seat;
    who = s.line.seat + (s.line.kind === 'clue' ? "'s clue" : ' says');
    line = s.line.text;
    cls = s.line.kind === 'clue' ? 'clue' : '';
    if (s.line.at?.length) at = '👉 at ' + s.line.at.map(n => n === s.you ? 'YOU' : n).join(' and ');
    if (thinking) at = `💭 ${s.speaker} is thinking…`;
  } else {
    who = s.phase === 'argument' ? 'The argument' : 'Clue round';
    line = thinking ? `${s.speaker} is thinking…` : s.phase === 'argument' ? 'Who smells wrong?' : 'The players are sitting down…';
    cls = 'quiet';
  }
  const box = $('bubble');
  const slot = seats.get(from)?.slot;
  if (slot) box.dataset.from = slot; else delete box.dataset.from;
  box.style.setProperty('--c', from ? look(from === s.you ? 'you' : from)[0] : '#c3b8e6');
  $('who').textContent = who;
  $('line').textContent = line;
  $('line').className = cls + (line.length > 120 ? ' long' : '');
  $('at').textContent = at;
}

function renderResult(s) {
  const r = s.result;
  const youWon = (r.winner === 'impostor') === s.impostor;
  const rounds = s.rounds || [];
  const name = n => n === s.you ? 'You' : n;
  $('verdict').textContent = !r.winner ? 'The game was ended early.' : !s.player ? (r.winner === 'impostor' ? 'The impostor wins!' : 'The impostor loses!') : youWon ? 'You win!' : 'You lose.';
  $('verdict').className = youWon || !s.player ? '' : 'lost';
  $('why').textContent = !r.winner ? 'The others were still arguing. Here is who it was.'
    : !r.out ? 'The last vote was a tie, so the impostor slips away.'
    : r.out !== r.impostor ? (r.out === s.you ? 'You were voted out, but you were not the impostor.' : `${r.out} was voted out, but was not the impostor.`)
    : rounds.length > 1 ? `The impostor was caught in vote number ${rounds.length}.` : 'The impostor was caught in the very first vote.';
  const key = `${s.game}`;
  if ($('votes').dataset.game === key) return; // the reveal plays once
  $('votes').dataset.game = key;
  $('votes').replaceChildren(...rounds.flatMap((round, n) => {
    const title = el('li', `Vote ${n + 1}: ${round.out ? `${round.out === s.you ? 'you were' : `${round.out} was`} out` : 'a tie'}`, 'title');
    return [...(rounds.length > 1 ? [title] : []), ...round.votes.map(v => el('li', `${name(v.from)} → ${v.to === s.you ? 'you' : v.to || 'nobody'}`))];
  }));
  // All the votes are on the page within 3 seconds, however many there were.
  [...$('votes').children].forEach((li, i, all) => li.style.setProperty('--i', i * Math.min(1, 5 / all.length)));
  $('unmaskFace').innerHTML = face(r.impostor === s.you ? 'you' : r.impostor);
  $('unmaskName').textContent = r.impostor === s.you ? 'You were the impostor' : `${r.impostor} was the impostor`;
  $('theWord').textContent = `The word was “${r.word}”.`;
  recap(s);
  $('notes').querySelector('ul').replaceChildren(...r.notes.map(n => el('li', `${n.seat}, ${n.kind}: ${n.text}`)));
}

// recap tells how it happened: what the impostor said next to what they were
// thinking, or, when that was the person, what the others made of them.
function recap(s) {
  const r = s.result, mine = r.impostor === s.you;
  const items = [];
  const row = (seat, said, thought) => {
    const li = el('li');
    li.style.setProperty('--c', look(seat)[0]);
    if (said) li.append(el('b', `${seat}: “${said}”`));
    li.append(el('span', `💭 ${thought}`));
    items.push(li);
  };
  if (mine) {
    r.notes.filter(n => n.kind === 'vote').forEach(n => row(n.seat, `I vote ${n.say === s.you ? 'you' : n.say}`, n.text));
  } else {
    const all = r.notes.filter(n => n.seat === r.impostor);
    const talk = all.filter(n => n.kind === 'talk');
    [...all.filter(n => n.kind === 'clue'), ...talk.slice(0, 2)]
      .forEach(n => row(n.seat, n.say, n.text));
  }
  const caught = [...new Set((s.rounds || []).flatMap(x => x.votes).filter(v => v.to === r.impostor).map(v => v.from === s.you ? 'you' : v.from))];
  const by = caught.length ? new Intl.ListFormat('en').format(caught) : 'nobody';
  items.push(el('li', `Who voted for ${mine ? 'you' : r.impostor}: ${by}.`));
  $('recap').hidden = !r.winner; // left before there were notes
  $('notes').hidden = !r.notes.length;
  $('recap').querySelector('h3').textContent = mine ? 'What they made of you'
    : r.winner === 'impostor' ? `How ${r.impostor} got away with it` : `What ${r.impostor} was up to`;
  $('recap').querySelector('ul').replaceChildren(...items);
}

// dock is the one instruction and the one main button.
function dock(s) {
  let todo = '', button = '', input = false, choices = [], live = false;
  const ask = s.ask;
  const speaker = s.speaker === s.you ? 'You' : s.speaker;
  if (!s.seated && s.phase !== 'result') {
    todo = 'You are watching. Take a seat in the next game?';
    button = 'Take a seat';
    input = true;
  } else if (!s.seated) {
    todo = 'Game over. Take a seat in the next one?';
    button = 'Take a seat';
    input = true;
  } else if (!s.player && s.phase !== 'result') {
    todo = `You are watching, ${s.you}. You are in the next game.`;
  } else if (s.phase === 'card') {
    const slow = (s.waiting || []).filter(n => n !== s.you);
    const mine = s.waiting?.includes(s.you);
    todo = mine ? 'Read your card, and keep it to yourself.' : `Waiting for ${slow.join(' and ')}.`;
    button = mine ? "I'm ready" : '';
  } else if (s.phase === 'result') {
    todo = (s.result ? 'Game over.' : s.note || 'The game stopped.') + (s.table.length > 1 ? ` Next game: ${s.table.map(n => n === s.you ? 'you' : n).join(', ')}.` : '');
    button = 'Play again';
  } else if (s.out) {
    todo = s.phase === 'out' && s.accused === s.you ? 'You have been voted out. See who voted for you, and watch the rest squirm.'
      : 'You are out, so just watch. You still win if they catch the impostor.';
    button = s.skip ? 'Skip to the end' : '';
  } else if (s.phase === 'out') {
    todo = 'Look at who voted for whom. The next round starts in a moment.';
  } else if (talking()) {
    todo = calledOut(s) ? "They're calling you out! Answer out loud, or type." : 'Talk now — accuse or defend. Press again when done.';
    button = "I'm done";
    input = live = true;
  } else if (ask?.kind === 'clue') {
    todo = (s.rounds?.length ? 'New round, new clue: ' : 'Your clue: ') + 'say 1 to 3 words. Misheard? Fix the text, then send.';
    button = 'Send clue';
    input = true;
  } else if (ask?.kind === 'vote') {
    todo = 'Tap who you think is the impostor.';
    choices = ask.choices;
  } else if (s.phase === 'argument') {
    todo = 'Listen for a weak clue. Jump in whenever you like (space bar).';
    button = 'Jump in';
  } else if (s.phase === 'vote') {
    todo = `Waiting for the votes: ${s.voted?.length || 0} of ${s.seats.length} are in.`;
  } else {
    todo = s.speaker ? `${speaker} is giving a clue. Listen — your turn is coming.` : 'The clue round is starting.';
  }
  const left = ask ? secondsLeft(ask) : 0;
  const urgent = ask?.kind === 'vote' || calledOut(s) && !ask.draft && !edited || ask?.kind === 'talk' && edited && left <= 15;
  $('clock').hidden = !(urgent || ask && ask.kind !== 'talk' && left <= 30);
  $('clock').textContent = `${left}s left`;
  $('missed').hidden = !s.missed || s.out;
  $('missed').textContent = {
    clue: 'You gave no clue in time, so the game went on.',
    talk: 'You did not answer, so the argument moved on.',
    vote: 'Time ran out before you voted.',
  }[s.missed] || '';
  if ($('do').textContent !== todo) $('do').textContent = todo;
  const main = $('main');
  main.hidden = !button;
  main.textContent = button;
  main.classList.toggle('live', live);
  const text = $('text');
  text.hidden = !input;
  text.placeholder = !s.seated ? 'Your name' : live ? 'Or type it here' : 'Say it or type it';
  if (input && !edited) text.value = ask?.draft || '';
  main.disabled = !s.seated ? !text.value.trim() : !!ask && ask.kind !== 'talk' && input && !text.value.trim();
  const wanted = choices.join('|');
  if ($('choices').dataset.names !== wanted) {
    $('choices').dataset.names = wanted;
    $('choices').replaceChildren(...choices.map(name => {
      const b = el('button', name);
      b.type = 'button';
      b.style.setProperty('--c', look(name)[0]);
      b.onclick = () => send('api/answer', { id: state.ask.id, text: name });
      return b;
    }));
  }
  if (ask?.refused) $('problem').textContent = problemFrom = ask.refused;
  else if (problemFrom) $('problem').textContent = problemFrom = '';
  $('status').textContent = [s.phase === 'result' ? '' : s.note, $('status').dataset.call].filter(Boolean).join(' ');
}

function render() {
  const s = state;
  if (!s) return;
  if ((s.ask?.id || 0) !== askID) {
    askID = s.ask?.id || 0;
    asked = Date.now();
    // Typing may have begun between pressing Jump in and being asked.
    if (s.ask?.jumped && edited) keepTyping();
    else {
      edited = false;
      $('text').value = '';
    }
    $('problem').textContent = '';
    if (s.ask?.kind === 'vote' || calledOut(s)) chime();
  }
  if (s.ask?.kind === 'talk' || s.phase !== 'argument') jumping = false;
  const lobby = s.phase === 'lobby';
  const card = s.phase === 'card' && s.player;
  $('lobby').hidden = !lobby;
  $('startForm').hidden = s.seated;
  $('seated').hidden = !s.seated;
  if (lobby) friends = s.table.filter(n => n !== s.you);
  $('people').replaceChildren(...s.table.map(n => {
    const li = el('li', n === s.you ? `${n} (you)` : n);
    li.style.setProperty('--c', look(n === s.you ? 'you' : n)[0]);
    return li;
  }));
  if (sizeFrom !== s.size) $('size').value = sizeFrom = s.size;
  const ais = $('size').value - s.table.length;
  $('fill').textContent = ais > 0 ? `${ais} AI player${ais > 1 ? 's' : ''} will take the other seats. Each friend who joins replaces one.` : 'The table is full, with no AI players.';
  $('inviteTop').hidden = lobby || card || s.player && s.phase !== 'result';
  $('card').hidden = !card;
  $('table').hidden = lobby || card;
  $('dock').hidden = lobby;
  $('steps').hidden = lobby;
  for (const li of $('steps').children) {
    const step = s.phase === 'out' ? 'vote' : s.phase;
    if (li.dataset.step === step) li.setAttribute('aria-current', 'step'); else li.removeAttribute('aria-current');
  }
  $('secret').hidden = !s.category || card || lobby;
  $('secret').textContent = s.impostor ? `You are the IMPOSTOR · category: ${s.category}` : `Your word: ${s.word} (${s.category})`;
  $('openHistory').hidden = lobby || card;
  $('flip').className = s.impostor ? 'impostor' : '';
  $('role').textContent = s.impostor ? 'You are the IMPOSTOR' : 'You are not the impostor';
  $('word').textContent = s.impostor ? '???' : s.word || '';
  $('category').textContent = `Category: ${s.category}`;
  $('goal').textContent = s.impostor
    ? 'You do not know the word. Bluff, listen, and get someone else voted out.'
    : 'One player does not know this word. Prove you know it without giving it away, then vote them out.';

  joinSides(s.seats.filter(seat => !seat.user).length);
  renderSeats(s);
  $('table').classList.toggle('over', !!s.result);
  $('bubble').hidden = !!s.result;
  $('result').hidden = !s.result;
  if (s.result) renderResult(s); else bubble(s);
  if (s.phase !== shownPhase) {
    $('banner').classList.toggle('go', s.phase === 'argument');
    if (s.phase === 'result') scrollTo(0, 0);
    shownPhase = s.phase;
  }
  dock(s);
  document.title = s.ask && !s.ask.jumped ? '👉 Your turn — Impostor' : title;
  $('log').replaceChildren(...s.history.map(l => {
    const li = el('li');
    const who = el('b', l.seat + ({ clue: "'s clue: ", vote: ' ' }[l.kind] ?? ': '));
    who.style.setProperty('--c', look(l.seat === s.you ? 'you' : l.seat)[0]);
    li.append(who, l.text);
    return li;
  }));
  if (gain) gain.gain.value = micOpen() ? 1 : 0;
  // Jumping in silences the others at once, before the server has stopped them.
  // Friends are still heard, as they may be answering.
  for (const [user, v] of voices) v.audio.volume = talking() && user.startsWith('ai-') ? 0 : 1;
}

// Faces move with the real sound of their voices.
function animate() {
  for (const [name, { card, user }] of seats) {
    const voice = voices.get(user || 'ai-' + name.toLowerCase());
    let level = 0;
    if (voice) {
      if (voice.audio.srcObject && voice.audio.srcObject !== voice.stream) {
        voice.stream = voice.audio.srcObject;
        voice.level = meter(voice.stream);
      }
      level = voice.level() * voice.audio.volume;
    } else if (card.classList.contains('me') && micOpen()) {
      level = micLevel();
    }
    card.style.setProperty('--level', level.toFixed(2));
  }
  requestAnimationFrame(animate);
}

function jump() {
  jumping = true;
  edited = false;
  render();
  send('api/floor', { open: true });
}

$('startForm').onsubmit = async event => {
  event.preventDefault();
  enterCall();
  try {
    await post('api/sit', { name: $('name').value });
    $('startProblem').textContent = '';
    localStorage.name = $('name').value;
  } catch (error) {
    $('startProblem').textContent = error.message;
  }
};

$('begin').onclick = () => {
  enterCall();
  post('api/start', { size: Number($('size').value) }).then(() => { $('startProblem').textContent = ''; }, error => { $('startProblem').textContent = error.message; });
};

$('size').onchange = render;

for (const button of [$('invite'), $('inviteTop')]) {
  const label = button.textContent;
  button.onclick = async () => {
    try {
      await navigator.clipboard.writeText(location.href);
      button.textContent = 'Copied';
    } catch {
      button.textContent = location.href; // to copy by hand
      return;
    }
    setTimeout(() => { button.textContent = label; }, 2000);
  };
}

$('act').onsubmit = event => {
  event.preventDefault();
  const s = state, text = $('text').value.trim();
  enterCall();
  if (!s.seated) send('api/sit', { name: text });
  else if (s.phase === 'card') send('api/ready');
  else if (s.out && s.phase !== 'result') send('api/leave');
  else if (s.phase === 'result') send('api/start');
  else if (talking()) {
    jumping = false;
    if (s.ask && edited && text) send('api/answer', { id: s.ask.id, text });
    else send('api/floor', { open: false });
    render();
  } else if (s.ask) send('api/answer', { id: s.ask.id, text });
  else if (s.phase === 'argument') jump();
};

// keepTyping tells the server, at most once a second, what is in the box.
function keepTyping() {
  typedAt = Date.now();
  sending ||= setTimeout(() => {
    sending = 0;
    if (state.ask && state.ask.kind !== 'vote' && edited) post('api/typed', { id: state.ask.id, text: $('text').value }).catch(() => {}); // the turn may just have ended
  }, 500);
}

$('text').oninput = () => {
  edited = true;
  $('main').disabled = state.ask?.kind !== 'talk' && !$('text').value.trim();
  keepTyping();
};

addEventListener('keydown', event => {
  if (event.code !== 'Space' || event.repeat || state?.phase !== 'argument' || state.out || !state.player) return;
  if (event.target.closest('input, button, summary, dialog')) return; // they use the space bar themselves
  event.preventDefault();
  $('act').requestSubmit();
});
addEventListener('pointerdown', () => audio?.resume());
$('openHistory').onclick = () => $('history').showModal();
setInterval(() => {
  if (!state?.ask) return;
  dock(state);
  if (state.ask.kind === 'vote' && secondsLeft(state.ask) === 20) chime();
}, 1000);

$('name').value = localStorage.name || '';
try {
  invite = await (await post('api/join')).json();
  new EventSource('api/events').onmessage = event => {
    state = JSON.parse(event.data);
    render();
    // After a reload in the middle of a game, get back on the call.
    if (state.player && !['lobby', 'result'].includes(state.phase)) enterCall();
  };
  requestAnimationFrame(animate);
} catch (error) {
  console.error(error);
  $('lobby').hidden = false;
  $('startProblem').textContent = 'The server did not answer. Reload to try again.';
}
