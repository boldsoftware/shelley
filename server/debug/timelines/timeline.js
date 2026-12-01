(() => {
  const esc = v => String(v ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  const types = {thinking:'LLM request',chat:'Chat',compaction:'Compaction',search:'Searching',read:'Reading',edit:'Editing',test:'Testing',build:'Building',delegate:'Delegating',message:'Messaging',browser:'Browser',command:'Command'};
  const clock = seconds => seconds < 60 ? `${seconds.toFixed(1)}s` : seconds < 3600 ? `${(seconds / 60).toFixed(1)}m` : `${(seconds / 3600).toFixed(1)}h`;

  // The last compaction of each back-to-back run. compact_in_place index calls
  // and the LLM requests that issued compact_in_place are bookkeeping, as are
  // indirect calls, so they do not break a run.
  function lastCompactions(events) {
    const requests = new Set(events.filter(e => e.label === 'compact_in_place').map(e => e.request_id));
    const steps = events.filter(e => e.category === 'compaction' || !(e.label === 'compact_in_place' || e.purpose || requests.has(e.id)));
    return steps.filter((e, i) => e.category === 'compaction' && steps[i + 1]?.category !== 'compaction');
  }

  function inputDetail(e) {
    if (e.kind !== 'tool') return e.purpose ? `<p>Purpose: ${esc(e.purpose)}</p>` : '';
    let summary = '';
    if (e.category === 'compaction') {
      const ranges = e.input.collapse || [], latest = ranges.at(-1);
      summary = `<p class="compact-summary">${ranges.length} summary ranges · ${(e.input.trim || []).length} trim targets</p>`;
      if (latest) summary += `<details class="compact-note"><summary>Latest summary · messages ${esc(latest.from)}–${esc(latest.to)}</summary><p>${esc(latest.note)}</p></details>`;
    } else if (e.input?.command) {
      summary = `<pre class="tool-command">${esc(e.input.command)}</pre>`;
    }
    return `${summary}<details class="raw-input" data-index="${e.index}"><summary>Raw tool input</summary><pre></pre></details>`;
  }

  function historyRow(e, first) {
    const duration = (e.timed ? `Recorded duration: ${clock(e.seconds)}.` : 'Duration was not recorded; shown as a point.')
      + (e.kind === 'llm' ? ' Request time is not isolated thinking time.' : '')
      + (e.tool_seconds != null ? ` Includes the requesting LLM call${e.request_seconds != null ? ` (${clock(e.request_seconds)})` : ''} and tool execution (${clock(e.tool_seconds)}).` : '');
    return `<details class="activity-row" id="activity-${e.index}">
      <summary>
        <span class="activity-arrow"></span>
        <span class="activity-at">${clock((e.begin - first) / 1000)}</span>
        <span class="activity-kind"><i class="sw t-${e.category}"></i>${types[e.category]}</span>
        <span class="activity-label" title="${esc(e.actor)}">${esc(e.label)}${e.error ? ' <strong class="error">failed</strong>' : ''}</span>
        <span class="activity-duration">${e.timed ? clock(e.seconds) : 'Unknown'}</span>
      </summary>
      <div class="activity-detail">
        <p>${esc(e.actor)}${e.model ? ` · ${esc(e.model)}` : ''} · ${esc(new Date(e.begin).toLocaleString())}</p>
        <p>${duration}</p>
        ${e.kind === 'llm' ? `<p>Tokens: ${esc(e.tokens.toLocaleString())} · output ${esc(e.usage.output_tokens.toLocaleString())}</p>` : ''}
        ${inputDetail(e)}
      </div>
    </details>`;
  }

  function render(root, lanes, showIdle = false, contextId = '@all', viewport) {
    const graphsOpen = !!root.querySelector('[data-usage]')?.open;
    TimelineGraphs.unmount();
    const drawn = lanes.filter(lane => lane.events.length);
    const all = drawn.flatMap(lane => lane.events).sort((a, b) => a.begin - b.begin);
    if (!all.length) { root.innerHTML = '<p class="muted">No recorded activity for this conversation.</p>'; return; }
    all.forEach((e, i) => e.index = i);

    // Idle: gaps of 10s+ with nothing running on any agent.
    const first = all[0].begin, end = Math.max(...all.map(e => e.finish)), idle = [];
    let busyUntil = first;
    for (const e of all) {
      if (e.begin - busyUntil >= 10000) idle.push({start: busyUntil, end: e.begin});
      busyUntil = Math.max(busyUntil, e.finish);
    }
    const idleMs = idle.reduce((sum, gap) => sum + gap.end - gap.start, 0);
    const position = time => time - first - (showIdle ? 0 : idle.reduce((sum, gap) => sum + Math.max(0, Math.min(time, gap.end) - gap.start), 0));
    const span = Math.max(position(end), 1), x = time => position(time) / span, pct = f => `${f * 100}%`;

    let labels = '', tracks = '';
    drawn.forEach((lane, laneIndex) => {
      const slots = [], rows = [];
      for (const e of lane.events) {
        let slot = slots.findIndex(until => until <= e.begin);
        if (slot < 0) { slot = slots.length; slots.push(0); rows.push(''); }
        slots[slot] = e.finish;
        const width = x(e.finish) - x(e.begin);
        const title = esc(`${types[e.category]} · ${e.label} · ${e.timed ? clock(e.seconds) : 'duration unknown'}${e.error ? ' · failed' : ''}`);
        rows[slot] += `<button class="blk t-${e.category}${e.timed ? '' : ' point'}${e.error ? ' err' : ''}" data-index="${e.index}" data-kind="${e.category}" style="left:${pct(x(e.begin))};width:${pct(width)}" title="${title}" aria-label="${title}" aria-expanded="false">${width > .05 ? types[e.category] : ''}</button>`;
      }
      let until = lane.events[0].begin, gaps = '';
      for (const e of lane.events) {
        const gap = e.begin - until;
        if (showIdle && gap >= 10000) gaps += `<span class="gap" style="left:${pct((until - first) / span)};width:${pct(gap / span)}" title="No recorded activity · ${clock(gap / 1000)}">${gap / span > .04 ? clock(gap / 1000) : ''}</span>`;
        until = Math.max(until, e.finish);
      }
      rows.forEach((blocks, i) => {
        const name = i ? `Parallel ${i}` : laneIndex === 0 && lane.main ? 'main' : lane.name;
        labels += `<div class="lane-label" title="${esc(lane.name)}"><span>${esc(name)}</span>${i ? '' : `<small>${esc(lane.model || '')}</small>`}</div>`;
        tracks += `<div class="lane"><div class="track">${i ? '' : gaps}${blocks}</div></div>`;
      });
    });
    const compactions = drawn.flatMap(lane => lastCompactions(lane.events)).map(e => ({x: x(e.finish), title: `Compaction · ${e.actor}${e.error ? ' · failed' : ''}`}));
    const markers = compactions.map(c => `<span class="compaction-marker" style="left:${pct(c.x)}" title="${esc(c.title)}"></span>`).join('');
    const present = new Set(all.map(e => e.category));
    const legend = Object.entries(types).filter(([key]) => present.has(key)).map(([key, label]) => `<button class="legend-filter" data-kind-filter="${key}" aria-pressed="false"><i class="sw t-${key}"></i>${label}</button>`).join('');
    const axis = Array.from({length: 6}, (_, i) => `<span style="left:${i * 20}%">${clock(span / 1000 * i / 5)}</span>`).join('');
    const options = '<option value="@all"'+(contextId==='@all'?' selected':'')+'>All agents</option><option value="@helpers"'+(contextId==='@helpers'?' selected':'')+'>Subagents only</option>' + lanes.map(lane => `<option value="${esc(lane.id)}"${lane.id === contextId ? ' selected' : ''}>${esc(lane.name)}</option>`).join('');

    const aggregate = contextId.startsWith('@');
    const scope = contextId==='@all' ? lanes : contextId==='@helpers' ? lanes.slice(1) : lanes.filter(l=>l.id===contextId);
    const scoped = scope.flatMap(l=>(l.calls || []).map(r=>({...r,actor:l.name})));
    const calls = scoped.map(r=>({...r, a:Date.parse(r.start), b:Date.parse(r.end)})).filter(r=>Number.isFinite(r.a)&&Number.isFinite(r.b)&&r.b>=r.a);
    const fields = [['cache_read_input_tokens','cached','Cache read'],['cache_creation_input_tokens','write','Cache write'],['input_tokens','input','Other input']];
    const outputFields = [['output_tokens','output','Output']], keys = [...fields,...outputFields];
    const bucketCount = 80, bins = Array.from({length:bucketCount},(_,i)=>({i,calls:[],usage:Object.fromEntries(keys.map(([k])=>[k,0]))}));
    for(const r of calls){const bin=bins[Math.min(bucketCount-1,Math.max(0,Math.floor(x(r.b)*bucketCount)))];bin.calls.push(r);for(const [k] of keys)bin.usage[k]+=r.usage[k];}
    const plot = aggregate ? bins.filter(b=>b.calls.length) : calls;
    const inMax = Math.max(1,...plot.map(r=>fields.reduce((s,[k])=>s+r.usage[k],0))), outMax = Math.max(1,...plot.map(r=>r.usage.output_tokens));
    const freshFields=fields.slice(1), freshMax=Math.max(1,...plot.map(r=>freshFields.reduce((s,[k])=>s+r.usage[k],0)));
    const latency=r=>aggregate ? Math.max(0,...r.calls.map(c=>c.seconds||0)) : r.seconds||0;
    const latencyMax=Math.max(1,...plot.map(latency));
    const series=[['input','All input',fields,inMax],['fresh','Uncached input',freshFields,freshMax],['output','Generated output',outputFields,outMax],['latency',aggregate?'Slowest request':'Request time',null,latencyMax]];
    const stack = (r, key, parts, max) => {
      const segments = parts ? parts.map(([k,color])=>`<i class="tok-${color}" style="height:${r.usage[k]/max*100}%"></i>`).join('') : `<i class="tok-latency" style="height:${latency(r)/max*100}%"></i>`;
      const title = esc((aggregate ? `${r.calls.length} requests completed` : clock(r.seconds)) +' · '+(parts?parts.map(([k,,label])=>`${label}: ${r.usage[k].toLocaleString()}`).join(' · '):`Request time: ${clock(latency(r))}`) + (!aggregate&&r.thinking?.length ? ' · Thinking text recorded' : ''));
      const link = aggregate ? `data-bin="${r.i}"` : `data-request="${esc(r.id)}"`;
      return `<button class="tok-call${r.thinking?.length?' has-thinking':''}" ${link} data-series="${key}" style="left:${pct(aggregate?r.i/bucketCount:x(r.a))};width:${pct(aggregate?1/bucketCount:Math.max(0,x(r.b)-x(r.a)))}" title="${title}" aria-label="${title}" aria-pressed="false">${segments}</button>`;
    };
    const rails = series.map(([key,label,parts,max])=>`<div class="token-rail ${key}-rail" aria-label="${label} over time">${plot.map(r=>stack(r,key,parts,max)).join('')}</div>`).join('');
    const axisValue=(key,n)=>key==='latency'?clock(n):Intl.NumberFormat(undefined,{notation:'compact',maximumFractionDigits:1}).format(n);
    const railLabels=series.map(([key,label,,max])=>`<div class="token-rail-label"><strong>${label}</strong><small>${axisValue(key,max)}</small><small>${axisValue(key,max/2)}</small><small>0</small></div>`).join('');
    const sum = (list,k) => list.reduce((a,r)=>a+r.usage[k],0);
    const inputTotal = list=>fields.reduce((a,[k])=>a+sum(list,k),0);
    const helperCalls = lanes.slice(1).flatMap(l=>l.calls || []), allCalls=lanes.flatMap(l=>l.calls || []);
    const number = v=>v.toLocaleString(), cacheTotal = sum(scoped,'cache_read_input_tokens');
    const helperSummary = `${number(inputTotal(helperCalls))} input · ${number(sum(helperCalls,'output_tokens'))} output${inputTotal(allCalls)?` · ${Math.round(100*inputTotal(helperCalls)/inputTotal(allCalls))}% of chat input`:''}`;
    const biggest = (list, score) => list.reduce((best,e)=>score(e)>score(best)?e:best,null);
    const peak = biggest(bins,b=>(b?.usage.input_tokens||0)+(b?.usage.cache_creation_input_tokens||0));
    const longest = biggest(calls,r=>r?.seconds||0);
    const scopedTools = scope.flatMap(l=>l.events.filter(e=>e.kind==='tool'));
    const slowTool = biggest(scopedTools,e=>e?.tool_seconds??e?.seconds??0);
    const findings = [peak&&`<button type="button" data-peak>Peak input not from cache · ${number(peak.usage.input_tokens+peak.usage.cache_creation_input_tokens)}</button>`,longest&&`<button type="button" data-slow-request>Slowest request · ${clock(longest.seconds)}</button>`,slowTool&&`<button type="button" data-slow-tool>Slowest tool · ${esc(slowTool.label)} · ${clock(slowTool.tool_seconds??slowTool.seconds)}</button>`].filter(Boolean).join('');
    const tokenLegend = [...fields,['output_tokens','output','Output']].map(([,c,l])=>`<span><i class="tok-${c}"></i>${l}</span>`).join('');
    root.innerHTML = `<section class="tl">
      <div class="tl-heading">
        <span>${drawn.length} agent${drawn.length === 1 ? '' : 's'} · ${clock(span / 1000)} shown${!showIdle && idleMs ? ` · ${clock(idleMs / 1000)} idle hidden` : ''}</span>
        <div class="tl-controls">
          <label>Token tracks <select data-context aria-label="Token track agent">${options}</select></label>
          <button type="button" data-zoom-out aria-label="Zoom out">−</button><button type="button" data-zoom-in aria-label="Zoom in around selection">+</button><button type="button" data-fit>Fit</button>
          <label class="idle-toggle"><input type="checkbox" data-idle${showIdle ? ' checked' : ''}> Show idle time</label>
        </div>
      </div>
      <div class="legend">${legend}<button class="legend-filter legend-clear" disabled>Clear</button></div>
      <div class="token-readout">
        <div class="token-hover" aria-label="Hovered time window">Hover a bar to read the numbers. Click to inspect the request.</div>
        <div class="token-legend">${tokenLegend}${aggregate?'':'<span>◆ Thinking text recorded</span>'}</div>
      </div>
      <div class="timeline-grid">
        <div class="lane-labels">${labels}
          <div class="inspector-spacer" hidden></div>${railLabels}
          <div class="native-graph-label"><strong>Usage graphs</strong><span>Cost: all agents</span></div>
        </div>
        <div class="tl-scroll"><div class="tl-inner">
          <div class="timeline-plot"><div class="tl-axis">${axis}</div>${tracks}${markers}</div><section class="timeline-inspector" hidden aria-label="Selected activity"></section>${rails}<div class="token-crosshair" hidden></div>
          <details class="usage-details" data-usage${graphsOpen ? ' open' : ''}><summary>Graphs and cost tables</summary><div class="native-graphs"></div></details>
        </div></div>
      </div>
      <p class="timeline-help">Pinch or Ctrl + scroll to zoom · Shift + scroll to pan · ${showIdle?'Wall time':'Long idle gaps hidden'} · ${aggregate?'Usage grouped by request end time':'Bar width shows request duration'}</p>
      <section class="token-summary" aria-label="Token diagnosis"><div><strong>Selected scope</strong> ${number(inputTotal(scoped))} input · ${number(sum(scoped,'output_tokens'))} output${inputTotal(scoped)?` · ${Math.round(100*cacheTotal/inputTotal(scoped))}% of input from cache`:''}</div><div><strong>Subagents combined</strong> ${helperSummary}</div>${findings?`<div class="token-findings">${findings}</div>`:''}</section>
      <details class="activity-history"><summary>Activity history <span>${all.length.toLocaleString()} events · all agents</span></summary><div class="activity-rows">${all.map(e => historyRow(e, first)).join('')}</div></details>
    </section>`;

    const tl = root.querySelector('.tl'), $ = s => tl.querySelector(s);
    const rerender = () => render(root, lanes, $('[data-idle]').checked, $('[data-context]').value, {
      scale, left: scroll.scrollLeft, block: current?.dataset.index,
    });
    $('[data-idle]').addEventListener('change', rerender);
    $('[data-context]').addEventListener('change', rerender);

    // The chat graph mounts on first expansion. A stale toggle from a replaced
    // render must not mount into a detached node.
    const tokenLaneId = () => aggregate ? scope[0]?.id || lanes[0]?.id : contextId;
    const usage = $('[data-usage]'), graphs = $('.native-graphs');
    const showGraphs = () => {
      if (usage.open && usage.isConnected && !graphs.hasChildNodes())
        TimelineGraphs.mount(graphs, lanes, tokenLaneId(), x, compactions.map(c => c.x), showIdle ? 'Elapsed time · shared with timeline' : 'Active time · shared with timeline');
    };
    usage.addEventListener('toggle', showGraphs);
    showGraphs();

    tl.querySelectorAll('.raw-input').forEach(details => details.addEventListener('toggle', () => {
      const pre = details.querySelector('pre');
      if (details.open && !pre.textContent) pre.textContent = JSON.stringify(all[details.dataset.index].input, null, 2);
    }));

    const buttons = [...tl.querySelectorAll('[data-kind-filter]')], blocks = [...tl.querySelectorAll('.blk')], selected = new Set();
    const focus = kind => blocks.forEach(b => { b.style.opacity = kind && b.dataset.kind !== kind ? '.14' : ''; });
    function filter() {
      buttons.forEach(b => b.setAttribute('aria-pressed', selected.has(b.dataset.kindFilter)));
      blocks.forEach(b => { b.hidden = selected.size > 0 && !selected.has(b.dataset.kind); });
      $('.legend-clear').disabled = !selected.size;
    }
    for (const b of buttons) {
      const kind = b.dataset.kindFilter;
      b.addEventListener('mouseenter', () => focus(kind));
      b.addEventListener('mouseleave', () => focus(''));
      b.addEventListener('focus', () => focus(kind));
      b.addEventListener('blur', () => focus(''));
      b.addEventListener('click', () => { selected.has(kind) ? selected.delete(kind) : selected.add(kind); filter(); });
    }
    $('.legend-clear').addEventListener('click', () => { selected.clear(); filter(); focus(''); });

    const inspector = $('.timeline-inspector');
    const duration = seconds => seconds == null ? 'Unknown' : seconds < 1 ? `${Math.round(seconds*1000)}ms` : clock(seconds);
    const requests = new Map(lanes.flatMap(l => (l.calls || []).map(r => [r.id, {...r, actor:l.name}])));
    const counts = new Map();
    for (const e of all) if (e.request_id) counts.set(e.request_id, (counts.get(e.request_id) || 0) + 1);
    const tokenButtons = [...tl.querySelectorAll('.tok-call')];
    const scroll = $('.tl-scroll');
    let current, currentRequest, scale = 1;
    function zoom(next, cursor) {
      const oldWidth = $('.tl-inner').offsetWidth, w = scroll.clientWidth;
      if(!w || !oldWidth)return;
      scale = Math.min(16,Math.max(1,next));
      const selected = current || tokenButtons.find(b=>b.getAttribute('aria-pressed')==='true');
      const box = selected?.getBoundingClientRect();
      const x = cursor!=null ? scroll.scrollLeft+cursor : box ? scroll.scrollLeft+box.left-scroll.getBoundingClientRect().left+box.width/2 : scroll.scrollLeft+w/2;
      const anchor = cursor ?? Math.max(0,Math.min(w,x-scroll.scrollLeft));
      $('.tl-inner').style.width = `${scale*100}%`;
      scroll.scrollLeft = x/oldWidth*$('.tl-inner').offsetWidth-anchor;
      $('[data-zoom-in]').disabled=scale>=16;
      $('[data-zoom-out]').disabled=scale<=1;
    }
    $('[data-zoom-in]').onclick=()=>zoom(scale*2);
    $('[data-zoom-out]').onclick=()=>zoom(scale/2);
    $('[data-fit]').onclick=()=>zoom(1);
    zoom(viewport?.scale ?? 1);
    if (viewport) scroll.scrollLeft = viewport.left;
    scroll.addEventListener('wheel',event=>{
      if(event.metaKey||(!event.ctrlKey&&!event.shiftKey))return;
      const dy=event.deltaY*(event.deltaMode===1?16:event.deltaMode===2?scroll.clientWidth:1);
      if(!dy)return;
      event.preventDefault();
      if(event.shiftKey&&!event.ctrlKey){scroll.scrollLeft+=dy;return;}
      zoom(scale*Math.exp(-dy*.0028),event.clientX-scroll.getBoundingClientRect().left);
    },{passive:false});
    let pinch, gestureScale;
    const touchFrame = event => {
      if(event.touches.length!==2){pinch=null;return;}
      const [a,b]=event.touches;
      const distance=Math.hypot(b.clientX-a.clientX,b.clientY-a.clientY);
      const center=(a.clientX+b.clientX)/2-scroll.getBoundingClientRect().left;
      if(pinch&&pinch.distance>0&&distance>0&&event.cancelable){
        event.preventDefault();
        zoom(scale*distance/pinch.distance,pinch.center);
        scroll.scrollLeft+=pinch.center-center;
      }
      pinch={distance,center};
    };
    scroll.addEventListener('touchstart',event=>{pinch=null;touchFrame(event);},{passive:true});
    scroll.addEventListener('touchmove',touchFrame,{passive:false});
    for(const type of ['touchend','touchcancel'])scroll.addEventListener(type,()=>{pinch=null;},{passive:true});
    scroll.addEventListener('gesturestart',event=>{event.preventDefault();gestureScale=scale;});
    scroll.addEventListener('gesturechange',event=>{
      event.preventDefault();
      if(!pinch&&gestureScale!=null)zoom(gestureScale*event.scale,event.clientX-scroll.getBoundingClientRect().left);
    });
    scroll.addEventListener('gestureend',()=>{gestureScale=null;});
    const hover = $('.token-hover'), crosshair=$('.token-crosshair');
    scroll.addEventListener('pointermove',event=>{
      const axis=$('.timeline-plot').getBoundingClientRect(), fraction=Math.max(0,Math.min(.999999,(event.clientX-axis.left)/axis.width));
      const b=event.target.closest('.tok-call');
      const r=aggregate?bins[Math.floor(fraction*bucketCount)]:b?requests.get(b.dataset.request):null;
      crosshair.hidden=false;crosshair.style.left=`${$('.timeline-plot').offsetLeft+fraction*axis.width}px`;
      const begin=aggregate?Math.floor(fraction*bucketCount)*span/bucketCount:fraction*span, end=begin+span/bucketCount;
      const when=aggregate?`${clock(begin/1000)}–${clock(end/1000)}`:clock(begin/1000);
      if(!r||(aggregate&&!r.calls.length)){hover.textContent=`${when} · No request ${aggregate?'completed in this window':'selected here'}`;return;}
      const list=aggregate?r.calls:[r], total=inputTotal(list), cached=sum(list,'cache_read_input_tokens');
      const agents=new Set(list.map(r=>r.actor)).size;
      hover.textContent=`${when}  •  ${number(total-cached)} uncached  /  ${number(sum(list,'output_tokens'))} output  /  ${clock(latency(r))} ${aggregate?'slowest':'request'}  •  ${list.length} ${list.length===1?'request':'requests'}${aggregate?` across ${agents} ${agents===1?'agent':'agents'}`:''}${total?` · ${Math.round(100*cached/total)}% of input cached`:''}`;
    });
    scroll.addEventListener('pointerleave',()=>{crosshair.hidden=true;});
    function close() {
      if (current) {current.classList.remove('sel');current.setAttribute('aria-expanded','false');}
      current = null; currentRequest = null; tokenButtons.forEach(b=>b.setAttribute('aria-pressed','false')); inspector.hidden = true; inspector.replaceChildren();
      $('.inspector-spacer').hidden=true;
    }
    function open(b, request) {
      const e = request || all[b.dataset.index], r = e.kind === 'tool' ? requests.get(e.request_id) : e;
      close(); current = b; currentRequest = r?.id;
      if(b){b.classList.add('sel');b.setAttribute('aria-expanded','true');}
      tokenButtons.forEach(b=>b.setAttribute('aria-pressed',!!currentRequest && b.dataset.request===currentRequest));
      const usage = r?.usage;
      const metrics = usage ? [['Cached input',usage.cache_read_input_tokens],['Cache writes',usage.cache_creation_input_tokens],['Other input',usage.input_tokens],['Output',usage.output_tokens]] : [];
      const toolTime = e.tool_seconds ?? e.seconds;
      const shared = counts.get(r?.id) || 0;
      const totalInput = usage && (usage.input_tokens + usage.cache_read_input_tokens + usage.cache_creation_input_tokens);
      if(totalInput)metrics.push(['Input from cache',`${Math.round(100*usage.cache_read_input_tokens/totalInput)}%`]);
      inspector.innerHTML = `<div class="inspector-heading"><div><strong>${esc(e.label)}</strong><span>${esc(e.actor)} · +${clock(Math.max(0,((e.begin ?? Date.parse(e.start))-first)/1000))}${e.error ? ' · <b class="error">failed</b>' : ''}</span></div><button type="button" data-close-inspector>Close</button></div>
        <div class="inspector-metrics">${e.kind === 'tool' ? `<div>Tool time<strong>${duration(toolTime)}</strong></div>` : ''}${r ? `<div>${e.kind === 'tool' ? 'Issuing request' : 'Request time'}<strong>${duration(r.seconds)}</strong></div>` : '<div>Issuing request<strong>Not recorded</strong></div>'}${metrics.map(([label,value])=>`<div>${label}<strong>${esc((value || 0).toLocaleString())}</strong></div>`).join('')}</div>
        ${r ? `<p class="inspector-meta">${esc(r.model)}${shared > 1 ? ` · Request and tokens shared by ${shared} tool calls` : ''}${usage ? ' · Token counts are for the model request, not the tool output' : ''}</p>` : ''}`;
      inspector.querySelector('[data-close-inspector]').onclick = () => {const focus=b || tokenButtons.find(t=>t.getAttribute('aria-pressed')==='true');close(); focus?.focus({preventScroll:true});};
      {
        const parts = [ ...(r?.thinking?.length ? [['Recorded thinking',r.thinking.join('\n\n')]] : []), ...(e.kind !== 'tool' ? [] : [ ...(e.input != null ? [['Tool input', typeof e.input.command === 'string' ? e.input.command : JSON.stringify(e.input,null,2)]] : []), ['Tool output', (e.result || []).map(block=>block.Text || block.URL || `[Non-text result${block.MediaType ? `: ${block.MediaType}` : ''}]`).join('\n\n') || 'No output recorded.'] ]) ];
        if(parts.length){
          const tabs=document.createElement('div'), pre=document.createElement('pre');
          tabs.className='inspector-tabs';
          for(const [title,text] of parts){
            const button=document.createElement('button');button.type='button';button.textContent=title;
            button.setAttribute('aria-pressed','false');
            button.onclick=()=>{for(const tab of tabs.children)tab.setAttribute('aria-pressed',String(tab===button));pre.textContent=text;pre.scrollTop=0;};
            tabs.append(button);
          }
          inspector.append(tabs,pre);
          (Array.from(tabs.children).find(b=>b.textContent==='Tool output') || tabs.firstChild).click();
        }
      }
      if(r && !r.thinking?.length){const note=document.createElement('p');note.className='inspector-meta';note.textContent='No thinking text recorded. Time and tokens for thinking were not measured separately.';inspector.append(note);}
      inspector.hidden = false;
      $('.inspector-spacer').hidden=false;
    }
    for (const b of blocks) b.addEventListener('click', () => current === b ? close() : open(b));
    for(const b of tokenButtons)b.onclick=()=>{
      const r=requests.get(b.dataset.request);if(r){if(currentRequest===r.id&&!current)close();else open(null,r);}
    };
    function showBin(bin, metric='input') {
      const r = biggest(bin.calls,r=>r ? metric==='latency' ? r.seconds : metric==='output' ? r.usage.output_tokens : inputTotal([r]) - (metric==='fresh' ? r.usage.cache_read_input_tokens : 0) : -1);
      if(!r)return;
      open(null,r);
      const p=document.createElement('p');p.className='inspector-meta';p.textContent=`Window total: ${number(inputTotal(bin.calls))} input · ${number(sum(bin.calls,'output_tokens'))} output · ${bin.calls.length} requests. Showing the largest contributor to ${series.find(([key])=>key===metric)[1].toLowerCase()}.`;
      inspector.prepend(p);
      tokenButtons.filter(b=>+b.dataset.bin===bin.i).forEach(b=>b.setAttribute('aria-pressed','true'));
    }
    for(const b of tokenButtons.filter(b=>b.dataset.bin!=null))b.onclick=()=>showBin(bins[+b.dataset.bin],b.dataset.series);
    if(peak)$('[data-peak]').onclick=()=>showBin(peak,'fresh');
    if(longest)$('[data-slow-request]').onclick=()=>open(null,longest);
    if(slowTool)$('[data-slow-tool]').onclick=()=>{const b=blocks.find(b=>+b.dataset.index===slowTool.index);if(b)open(b);};
    const previous = blocks.find(b => b.dataset.index === viewport?.block);
    if (previous) open(previous);
  }
  window.ShelleyTimeline = {render};
})();
