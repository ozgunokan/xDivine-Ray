#!/usr/bin/env node
// The line that is up and answers nothing.
//
// An LTE router said "connected" for eight and a half hours while nothing came
// back over its line. The only trace was the core's DNS failing — a few hundred
// lines of "failed to read response length" — which sent the person looking at
// it after DNS. Restarting the interface fixed it in twenty seconds.
//
// The daemon now notices this from the interface's own counters and says so in
// status; this is where that has to be read, in words that point at the line.
//
//   node luci-app-xwrt/test/deadline.js
'use strict';
var stub = require('./lucistub.js');
stub.stubLuCI();
var i18n = stub.load('xwrt/i18n.js');
global._ = i18n.translate; global.i18n = i18n; i18n.use('tr');
global.xwrt = stub.load('xwrt.js');

var fixtures = require('./fixtures.js');
var view = stub.load('view/xwrt/status.js');

var fail = 0;
function check(name, cond) { console.log((cond ? 'ok   ' : 'FAIL ') + name); if (!cond) fail = 1; }

var base = {
	connected: true, core_running: true, mode: 'mixed',
	profile_id: 'p1', profile_name: 'divine', target_kind: 'profile',
	uptime_seconds: 3600, stats: { uplink: 1, downlink: 2 },
	version: '1.0.32', auto_connect: true
};

function page(extra) {
	var s = {};
	for (var k in base) s[k] = base[k];
	for (var j in (extra || {})) s[j] = extra[j];
	return view.render([ s, fixtures.CONFIG || {}, {} ]);
}
function text(extra) { return page(extra).textContent || ''; }

console.log('-- a line that answers');
check('nothing is said about the line',
	text({}).indexOf('cevap vermiyor') < 0);

console.log('\n-- a line that does not');
var dead = text({ line_stalled_since: '2026-12-04T08:31:00Z' });
check('the page says the internet line has stopped answering',
	dead.indexOf('İnternet hattı') >= 0 && dead.indexOf('cevap vermiyor') >= 0);
check('and that it is not the VPN or DNS',
	dead.indexOf('VPN\'de ya da DNS\'te değil') >= 0);
check('and what usually fixes it',
	dead.indexOf('Arayüzler') >= 0);
check('no restart count is invented when there were none',
	dead.indexOf('kez yeniden başlatıldı') < 0);

var restarted = text({ line_stalled_since: '2026-12-04T08:31:00Z', line_restarts: 2 });
check('restarts made for it are counted',
	restarted.indexOf('2 kez yeniden başlatıldı') >= 0);

console.log('\n-- the step in the log');
check('the log names the step in words',
	xwrt.stepLabel('line') === 'internet hattı');

console.log('\n-- the setting');
// The setting exists and is off by default: restarting somebody's WAN is
// theirs to allow.
var src = require('fs').readFileSync(require('path').join(__dirname,
	'..', 'htdocs', 'luci-static', 'resources', 'view', 'xwrt', 'settings.js'), 'utf8');
var m = src.match(/form\.Flag, 'wan_restart'[\s\S]*?o\.default = '(\d)'/);
check('there is a wan_restart switch', !!m);
check('and it is off unless turned on', m && m[1] === '0');

console.log('\n' + (fail ? 'the dead-line warning is wrong' :
	'a dead line is named as the line, with what to do about it'));
process.exit(fail);
