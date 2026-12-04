#!/usr/bin/env node
// A LAN with no internet on purpose.
//
// With the leak guard on, a VPN that is on and not connected keeps the LAN
// offline: that is the point of it. Unexplained, it is indistinguishable from a
// broken router, so the page has to say what it is and offer the way out.
//
//   node luci-app-xwrt/test/leakguard.js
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

function page(s) {
	var base = { version: '1.0.32', auto_connect: true, stats: {}, mode: 'mixed' };
	for (var k in s) base[k] = s[k];
	return view.render([ base, fixtures.CONFIG || {}, {} ]);
}
function text(s) { return page(s).textContent || ''; }

function buttons(node, label, out) {
	out = out || [];
	if (!node || typeof node !== 'object') return out;
	if ((node.tagName || '').toLowerCase() === 'button' &&
		(node.textContent || '').indexOf(label) >= 0) out.push(node);
	var kids = node.childNodes || node.children || [];
	for (var i = 0; i < kids.length; i++) buttons(kids[i], label, out);
	return out;
}

var DISCONNECT = 'Bağlantıyı kes';

console.log('-- connected, guard up (the normal case)');
var normal = text({ connected: true, core_running: true, leak_guard: true, profile_id: 'p1' });
check('nothing is said: the VPN is working',
	normal.indexOf('sızıntı koruması LAN') < 0);

console.log('\n-- not connected, guard holding');
var held = page({ connected: false, leak_guard: true });
var heldText = held.textContent || '';
check('the page says the LAN is offline because of the guard',
	heldText.indexOf('sızıntı koruması LAN\'ı internetten ayrı tutuyor') >= 0);
check('and that it keeps trying',
	heldText.indexOf('denemeye devam ediyor') >= 0);
check('and offers Disconnect as the way out',
	buttons(held, DISCONNECT).length >= 1);

console.log('\n-- not connected, no guard (VPN off)');
var off = page({ connected: false });
check('no banner', (off.textContent || '').indexOf('sızıntı koruması LAN') < 0);
check('and no Disconnect, there is nothing to disconnect',
	buttons(off, DISCONNECT).length === 0);

console.log('\n-- the setting');
var src = require('fs').readFileSync(require('path').join(__dirname,
	'..', 'htdocs', 'luci-static', 'resources', 'view', 'xwrt', 'settings.js'), 'utf8');
var m = src.match(/form\.Flag, 'kill_switch'[\s\S]*?o\.default = '(\d)'/);
check('there is a kill_switch switch', !!m);
check('and it is on unless turned off', m && m[1] === '1');

console.log('\n' + (fail ? 'the leak guard is not explained' :
	'a LAN kept offline by the leak guard says so, with the way out'));
process.exit(fail);
