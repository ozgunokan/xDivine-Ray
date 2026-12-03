#!/usr/bin/env node
// The first button on each row of the Servers page.
//
// The connected server's row said Connect, next to the green dot that said it
// was connected: the page contradicted itself, and the button looked like it
// would do nothing. What it does there is restart the tunnel on that server, so
// that row says Reconnect; every other row still says Connect, because there
// it moves the tunnel. Both are checked per row — a page that relabelled every
// button, or none, would pass a check that only looked for the word somewhere.
//
//   node luci-app-xwrt/test/reconnect.js
'use strict';
var stub = require('./lucistub.js');
stub.stubLuCI();
var i18n = stub.load('xwrt/i18n.js');
global._ = i18n.translate; global.i18n = i18n; i18n.use('tr');
global.xwrt = stub.load('xwrt.js');

var fail = 0;
function check(name, cond) { console.log((cond ? 'ok   ' : 'FAIL ') + name); if (!cond) fail = 1; }

var CONFIG = {
	profiles: [
		{ id: 'p1', name: 'amsterdam-1', address: '192.0.2.10', port: 443,
		  proto: 'vless', network: 'tcp', security: 'tls', source: 'manual' },
		{ id: 'p2', name: 'frankfurt-2', address: '192.0.2.11', port: 443,
		  proto: 'vless', network: 'tcp', security: 'tls', source: 'manual' }
	],
	groups: [
		{ id: 'g1', name: 'Avrupa', strategy: 'leastPing', members: [ 'p1', 'p2' ] },
		{ id: 'g2', name: 'Asya', strategy: 'leastPing', members: [ 'p2' ] }
	],
	subscriptions: [], settings: { active: 'p1', mode: 'mixed' }
};

// The label of the first button on the row that names `name`.
// The stub's selectors know tags and attributes, not classes, so the rows are
// picked out by their class attribute here.
function hasClass(el, c) {
	return (' ' + (el.getAttribute('class') || '') + ' ').indexOf(' ' + c + ' ') >= 0;
}
function firstButton(page, name) {
	var rows = page.querySelectorAll('div').filter(function(d) { return hasClass(d, 'tr'); });
	for (var i = 0; i < rows.length; i++) {
		var cell = rows[i].querySelectorAll('div').filter(function(d) { return hasClass(d, 'td'); })[0];
		if (!cell || cell.textContent.indexOf(name) < 0) continue;
		var b = rows[i].querySelectorAll('button')[0];
		return b ? b.textContent : null;
	}
	return null;
}

function page(status) {
	var view = stub.load('view/xwrt/profiles.js');
	return view.render([ CONFIG, status ]);
}

var base = { core_running: true, mode: 'mixed', stats: { uplink: 0, downlink: 0 } };
function status(extra) {
	var s = {};
	for (var k in base) s[k] = base[k];
	for (var k2 in extra) s[k2] = extra[k2];
	return s;
}

// 1. Connected to a single server.
var p = page(status({ connected: true, profile_id: 'p1', target_kind: 'profile' }));
check('the connected server\'s row says Reconnect',
	firstButton(p, 'amsterdam-1') === 'Yeniden bağlan');
check('another server\'s row still says Connect',
	firstButton(p, 'frankfurt-2') === 'Bağlan');
check('and so does every group, none of which is connected',
	firstButton(p, 'Avrupa') === 'Bağlan' && firstButton(p, 'Asya') === 'Bağlan');

// 2. Connected to a group: the same rule on the groups table.
p = page(status({ connected: true, profile_id: 'g1', target_kind: 'group' }));
check('the connected group\'s row says Reconnect',
	firstButton(p, 'Avrupa') === 'Yeniden bağlan');
check('the other group still says Connect', firstButton(p, 'Asya') === 'Bağlan');
check('and no single server claims to be connected',
	firstButton(p, 'amsterdam-1') === 'Bağlan' && firstButton(p, 'frankfurt-2') === 'Bağlan');

// 3. Selected but not connected — after a disconnect the setting still names
//    the last server. Nothing is running, so there is nothing to reconnect.
p = page(status({ connected: false, profile_id: 'p1', target_kind: 'profile' }));
check('a disconnected server is offered Connect, not Reconnect',
	firstButton(p, 'amsterdam-1') === 'Bağlan');

process.exit(fail);
