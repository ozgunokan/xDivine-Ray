#!/usr/bin/env node
// Connect carries the browser's clock.
//
// A router with no battery booted three weeks out, could not reach the network
// to learn the time, and so could not connect; LuCI's "Sync with browser"
// button fixed it by hand. The connect call now sends the browser's time so the
// daemon can do the same when the router is clearly wrong. As a string: ubus
// validates numbers as 32-bit, and milliseconds since 1970 do not fit.
//
//   node luci-app-xwrt/test/browserclock.js
'use strict';
var stub = require('./lucistub.js');
stub.stubLuCI();

var declared = {}, calls = [];
global.rpc = {
	declare: function(d) {
		declared[d.method] = d;
		return function() {
			calls.push({ method: d.method, args: Array.prototype.slice.call(arguments) });
			return Promise.resolve({});
		};
	}
};
var i18n = stub.load('xwrt/i18n.js');
global._ = i18n.translate; global.i18n = i18n;
var xwrt = stub.load('xwrt.js');

var fail = 0;
function check(name, cond) { console.log((cond ? 'ok   ' : 'FAIL ') + name); if (!cond) fail = 1; }

var d = declared.connect;
check('connect is declared', !!d);
check('connect declares id then client_time',
	d && JSON.stringify(d.params) === JSON.stringify([ 'id', 'client_time' ]));

var before = Date.now();
xwrt.connect('p1').then(function() {
	var after = Date.now();
	var c = calls.filter(function(x) { return x.method === 'connect'; })[0];
	check('connect was called', !!c);
	check('the id is passed through', c && c.args[0] === 'p1');
	var t = c && c.args[1];
	check('the browser time is a string', typeof t === 'string');
	check('the browser time is now, in milliseconds',
		/^[0-9]+$/.test(t) && +t >= before && +t <= after);
	process.exit(fail);
});
