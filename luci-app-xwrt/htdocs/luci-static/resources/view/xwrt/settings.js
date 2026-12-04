'use strict';
'require view';
'require form';
'require uci';
// The device lists come from LuCI's own view of the system rather than from
// this app: it already knows every interface on the box, including the ones
// that appeared after xwrt last looked.
'require network';
// This page talks to UCI rather than the daemon: LuCI renders, validates and
// commits the form, and nothing here calls the API. It still needs xwrt.js for
// the one thing every page needs — the stylesheet. Leaving it out is what made
// this the only page where the tab strips still scrolled sideways on a phone:
// the rules that stop that are in that stylesheet, and no view inserts it for
// another.
'require xwrt';
'require xwrt.i18n as i18n';

// Settings are edited straight in UCI rather than through the daemon's API.
// LuCI already knows how to render, validate and commit a UCI form, and the
// procd reload trigger on the xwrt config tells the daemon to pick the changes
// up, so an active connection is re-established with the new settings.

return view.extend({
	load: function() {
		// The detected devices come from the daemon, and a failure to reach it
		// must not stop the settings page from rendering: someone whose daemon
		// will not start is exactly the person who needs to change a setting.
		return Promise.all([
			uci.load('xwrt'),
			network.getDevices(),
			xwrt.env().catch(function() { return {}; })
		]);
	},

	render: function(data) {
		var m, s, o;
		var devices = (data && data[1]) || [];
		var env = (data && data[2]) || {};

		// What the daemon detected, so the list can say which entry is the one
		// in use right now. Typing a device name from memory is how the wrong
		// one gets set, and the wrong one here means traffic that is never
		// captured on a connection that otherwise looks healthy.
		var detectedLAN = (env.lan_devices || []).join(', ');
		var detectedWAN = env.wan_device || '';

		// Names only, without the loopback and without our own tunnel: neither
		// is ever the answer, and offering them invites the mistake.
		var names = devices.map(function(d) {
			return d.getName ? d.getName() : String(d);
		}).filter(function(n) {
			return n && n !== 'lo' && n.indexOf('xwrt') !== 0;
		}).sort();

		// A device the daemon named but the list does not have — a tunnel
		// interface, something brought up outside LuCI's model — still belongs
		// in the list, because it is demonstrably real.
		[ detectedWAN ].concat((env.lan_devices || [])).forEach(function(n) {
			if (n && names.indexOf(n) < 0) names.push(n);
		});

		// deviceOption turns a text field into a list of what this device
		// actually has, with automatic first and selected by default. It stays
		// a combobox rather than a plain dropdown so an interface that does not
		// exist yet can still be typed in.
		var deviceOption = function(o, detected) {
			o.value('', _('automatic'));
			names.forEach(function(n) {
				o.value(n, n === detected || (detected || '').split(', ').indexOf(n) >= 0
					? _('%s — detected now').format(n) : n);
			});
			o.placeholder = _('automatic');
			return o;
		};

		m = new form.Map('xwrt', _('xDivine-Ray settings'),
			_('Changing these settings reconnects the active session.'));

		s = m.section(form.NamedSection, 'main', 'xwrt');
		s.anonymous = true;
		s.addremove = false;

		s.tab('general', _('General'));
		s.tab('dns', _('DNS'));
		s.tab('routing', _('Routing'));
		s.tab('advanced', _('Advanced'));

		// --- general ---

		o = s.taboption('general', form.ListValue, 'mode', _('Capture mode'),
			_('How client traffic reaches the proxy core. NAT redirection cannot carry UDP, so every mode that proxies UDP uses either TPROXY or the TUN device.'));
		o.value('redirect', _('Redirect — TCP only (UDP is not proxied, QUIC leaks)'));
		o.value('mixed', _('Mixed — TCP by redirect, UDP through the TUN device (recommended)'));
		o.value('tproxy', _('TPROXY — TCP and UDP in the kernel, needs the tproxy module'));
		o.value('tun', _('TUN — everything through the tunnel'));
		o.default = 'mixed';

		// Only redirect mode can act on this, so it is only built in redirect
		// mode — rather than being declared always and hidden by LuCI's own
		// `depends`, which is how it was written first and which showed the
		// field in every mode on the build it was reported from. There is no
		// way to reproduce that here, so the safe thing is not to rely on it:
		// an option that is never created cannot be shown by anybody's form
		// machinery.
		//
		// The cost is that switching the mode reveals this only after saving,
		// since the page builds itself from the saved value. That is a smaller
		// surprise than a setting which claims to be about redirect mode while
		// sitting on a page where redirect is not selected.
		if ((uci.get('xwrt', 'main', 'mode') || 'mixed') === 'redirect') {
			o = s.taboption('general', form.Flag, 'block_quic', _('Refuse QUIC'),
				_('Redirect mode proxies TCP and lets UDP go straight out, so QUIC — which is what video sites use — bypasses the tunnel entirely. Where that direct path is filtered or slowed, the result is a video that stalls rather than an error. Refusing QUIC makes the browser fall back to TCP at once, which is proxied.'));
			o.default = '1';
		}

		o = s.taboption('general', form.Flag, 'proxy_router', _('Proxy the router\'s own traffic as well'),
			_('Capture not only forwarded LAN traffic but what the router itself produces. With this on, the device\'s own business — package updates, the DDNS client, NTP — goes through the tunnel too: sometimes that is the point, and sometimes it is how you lose remote access.'));
		o.default = '0';

		o = s.taboption('general', form.Flag, 'sync_time', _('Set the clock from the network'),
			_('Most routers have no battery-backed clock, so they boot in 1970 and wait for NTP — which here is on the far side of the tunnel. A wrong clock rejects every TLS certificate as not yet valid, and REALITY compares the client\'s clock against the server\'s inside a window the server sets, so a minute out can be a connection that never establishes and never says why. The time is read from three independent sites, over plain HTTP because validating a certificate would need the clock being looked for, and it is only used when two of them agree.'));
		o.default = '1';

		o = s.taboption('general', form.Flag, 'allow_lan', _('Open SOCKS/HTTP to the LAN'),
			_('Besides transparent capture, let LAN clients use the SOCKS and HTTP inbounds directly.'));
		o.default = '1';

		o = s.taboption('general', form.Flag, 'auto_connect', _('Connect on startup'),
			_('Connect to the last used server once the upstream link comes up. With this off the service never dials out on its own — not after a reboot, not after a restart — and you connect when you want to. On a line that has no internet except through the tunnel, leave it on.'));
		o.default = '1';

		o = s.taboption('general', form.Flag, 'kill_switch', _('Leak guard (kill switch)'),
			_('While the VPN is on, nothing from the LAN goes out around the tunnel: not while it reconnects, not after a failed connect, not on a connection opened before it came up, and not ping. If the tunnel cannot come up, devices have no internet until it does; Disconnect gives them the plain internet back. Devices and addresses set to bypass are not affected.'));
		o.default = '1';

		o = s.taboption('general', form.Flag, 'wan_restart', _('Restart a dead line'),
			_('A mobile line can stay up while nothing comes back over it, and the VPN then looks broken when it is not. That is always detected and shown on the status page. With this on, the internet interface is also restarted when it happens — at most once every 15 minutes — which is what usually brings such a line back.'));
		o.default = '0';

		o = s.taboption('general', form.Flag, 'update_check', _('Check for updates'),
			_('Ask once a day whether a newer version has been released, and say so on the About page. Nothing is ever installed without you pressing the button; this only decides whether the question is asked at all.'));
		o.default = '1';

		o = s.taboption('general', form.Value, 'update_repo', _('Update source'),
			_('The GitHub repository whose releases are offered, as owner/name. Change it only if you install from a fork.'));
		o.placeholder = 'ozgunokan/xDivine-Ray';
		o.depends('update_check', '1');

		o = s.taboption('general', form.ListValue, 'log_level', _('Core log level'));
		o.value('none', _('none'));
		o.value('error', _('error'));
		o.value('warning', _('warning'));
		o.value('info', _('info'));
		o.value('debug', _('debug'));
		o.default = 'warning';

		// --- dns ---

		o = s.taboption('dns', form.ListValue, 'dns_mode', _('DNS handling'),
			_('Resolving a name takes two steps: the client asks the router, and the router asks its own upstream DNS server. This setting decides the second step — the one that matters. If you are unsure, pick the first; it is the only option that works in every capture mode.'));
		o.value('dnsmasq', _('Send dnsmasq to the core — works in every mode (recommended)'));
		o.value('redirect', _('Capture port 53 only — for clients that set their own DNS'));
		o.value('off', _('Leave DNS alone — queries go to your ISP'));
		o.default = 'dnsmasq';

		// The choice looks like a preference and is not: one of the three stops
		// name resolution completely in TUN mode, and the way it fails gives no
		// hint that DNS is involved. Whatever it costs in screen space, it costs
		// less than the evening it takes to work out from the symptom.
		o = s.taboption('dns', form.DummyValue, '_dns_help');
		o.rawhtml = true;
		o.cfgvalue = function() {
			return '<div style="line-height:1.6">' +
				'<p><strong>' + _('Send dnsmasq to the core') + '</strong> — ' +
				_('dnsmasq hands the queries to the core, and the core sends them through the tunnel. Local names (DHCP names, .lan) keep working and no query leaks to your ISP. <strong>Required in TUN mode.</strong>') +
				'</p><p><strong>' + _('Capture port 53 only') + '</strong> — ' +
				_('This is not a variant of the one above, it does something else entirely: it sends only the clients that have typed in a DNS server of their own (8.8.8.8 and the like) to the core. Clients that ask the router never meet this rule — the router\'s own address is on the exempt list — so dnsmasq carries on using your ISP\'s DNS. The result: in redirect and mixed mode your queries go out in the open; <strong>in TUN mode no name resolves at all</strong>, because those queries leave through the tunnel and your ISP\'s server will not answer a stranger.') +
				'</p><p><strong>' + _('Leave DNS alone') + '</strong> — ' +
				_('The router\'s DNS configuration is left exactly as it is. This is the right choice if you have set up your own resolver (AdGuard, Unbound, DoH) and you are sure it leaves through the tunnel.') +
				'</p></div>';
		};

		// A plain address, or a URL. Both are accepted because the transport
		// matters here and the field used to hide it: an address alone becomes
		// DNS over TCP, which is what the core logs "failed to read response
		// length > EOF" about when the far end closes a pooled connection
		// between queries. The query is retried and resolution still works, but
		// the log fills with errors and each retry costs a round trip.
		//
		// DNS over HTTPS to the same address has no such problem — it is
		// carried over HTTP/2, which manages its own connections. It could not
		// even be typed here before, because the field insisted on a bare host.
		o = s.taboption('dns', form.Value, 'dns', _('Upstream DNS server'),
			_('A bare address is queried over TCP through the tunnel. A URL is used as written, so https://… is DNS over HTTPS — steadier, and it does not fill the log with connection-reset errors.'));
		// DoH first and by default: on a line through the tunnel it answered a
		// burst of cold lookups in about half the time TCP took. The TCP entry
		// is spelled tcp:// because a bare 1.1.1.1 — the old default — is read
		// as DoH now, so choosing TCP has to look like a choice.
		o.default = 'https://1.1.1.1/dns-query';
		o.value('https://1.1.1.1/dns-query', _('Cloudflare, over HTTPS (DoH) — recommended'));
		o.value('https://dns.google/dns-query', _('Google, over HTTPS (DoH)'));
		o.value('tcp://1.1.1.1', _('Cloudflare, over TCP'));
		o.value('8.8.8.8', _('8.8.8.8 — Google, over TCP'));
		o.validate = function(section, value) {
			if (!value || /^[a-z0-9+]+:\/\//i.test(value))
				return true;
			// Not a URL, so it has to be an address or a name.
			if (/^[A-Za-z0-9.:_-]+$/.test(value))
				return true;
			return _('Enter an address, a hostname, or a URL such as https://1.1.1.1/dns-query');
		};

		// Not "the DNS port". Clients keep asking dnsmasq on 53; this is where
		// dnsmasq forwards to, inside the router. 53 is the value people try
		// when DNS misbehaves, and the one that stops the tunnel from starting
		// at all — refused here, and replaced by the daemon if it gets in some
		// other way.
		o = s.taboption('dns', form.Value, 'dns_port', _('DNS inbound port'),
			_('An internal port on the router where the core answers DNS. Clients still use port 53; do not change this to fix DNS problems.'));
		o.datatype = 'port';
		o.default = '15353';
		o.validate = function(section, value) {
			if (String(value).trim() === '53')
				return _('53 belongs to dnsmasq, the resolver clients talk to. The core cannot share it; leave this at 15353.');
			return true;
		};

		// --- routing ---

		o = s.taboption('routing', form.DynamicList, 'bypass_ip', _('Exempt networks'),
			_('Destinations that never go through the proxy. LAN networks and private ranges are added on their own.'));
		o.datatype = 'ipmask4';

		o = s.taboption('routing', form.DynamicList, 'bypass_mac', _('Exempt clients'),
			_('LAN clients to leave outside the transparent proxy, by MAC address.'));
		o.datatype = 'macaddr';

		o = s.taboption('routing', form.Value, 'lan_device', _('LAN device'),
			_('Leave on automatic unless the Status page shows the wrong device. This is the interface LAN clients arrive on — usually the bridge.'));
		deviceOption(o, detectedLAN);

		o = s.taboption('routing', form.Value, 'wan_device', _('WAN device'),
			_('Leave on automatic unless the Status page shows the wrong device. This is the interface that reaches the internet.'));
		deviceOption(o, detectedWAN);

		o = s.taboption('routing', form.Flag, 'ipv6', _('Resolve IPv6 addresses'),
			_('Leaving this off keeps name resolution on IPv4 only, which avoids the broken IPv6 paths many providers have.'));
		o.default = '0';

		// --- advanced ---

		o = s.taboption('advanced', form.Value, 'xray_bin', _('Xray binary'));
		o.default = '/usr/bin/xray';

		o = s.taboption('advanced', form.Value, 'hev_bin', _('hev-socks5-tunnel binary'),
			_('Required in mixed and TUN modes.'));
		o.default = '/usr/bin/hev-socks5-tunnel';

		o = s.taboption('advanced', form.Value, 'socks_port', _('SOCKS port'));
		o.datatype = 'port';
		o.default = '10808';

		o = s.taboption('advanced', form.Value, 'http_port', _('HTTP proxy port'));
		o.datatype = 'port';
		o.default = '10809';

		o = s.taboption('advanced', form.Value, 'tproxy_port', _('Transparent port'));
		o.datatype = 'port';
		o.default = '12345';

		o = s.taboption('advanced', form.Value, 'stats_port', _('Core API port'),
			_('Local only (loopback); used to read the traffic counters.'));
		o.datatype = 'port';
		o.default = '10085';

		o = s.taboption('advanced', form.Value, 'api_port', _('Service API port'),
			_('Local only (loopback); used by this page and the command line tool.'));
		o.datatype = 'port';
		o.default = '8787';

		// The unit belongs in the label, not only in the description. A number
		// field whose unit has to be read a paragraph down is a field somebody
		// gets wrong by a factor of a thousand.
		o = s.taboption('advanced', form.Value, 'conn_idle', _('Idle connection timeout (seconds)'),
			_('How long a connection may carry nothing before it is closed. The default, 14400, is four hours. Phones keep one connection to their push service open for hours without sending anything; closing it is what makes notifications arrive late or not at all. It applies to the tunnel process as well as the core, whose own defaults are five minutes and would otherwise close such a connection first. UDP sessions are capped at ten minutes regardless, since nothing closes those and holding them costs memory. Lower it only if you know why.'));
		o.datatype = 'uinteger';
		o.default = '14400';

		// The other half of the same problem. The setting above stops this
		// device closing a quiet connection; this one stops everything out on
		// the line — the operator's NAT, a DPI box — from forgetting it.
		o = s.taboption('advanced', form.Value, 'keepalive', _('Keep-alive interval (seconds)'),
			_('How often the tunnel\'s connections to the server are made to carry something while nothing is being sent. The operator\'s equipment forgets a connection it has not seen traffic on, without telling either end; a phone\'s push connection riding inside it is lost until the phone\'s next heartbeat. WebSocket connections send a ping the server answers, and every TCP connection gets keepalive probes. The default is 30. Allowed: 10 to 600. -1 turns it off.'));
		o.datatype = 'integer';
		o.default = '30';

		// The setting that stops a game connecting, and nothing on any screen
		// would ever have said so.
		o = s.taboption('advanced', form.ListValue, 'sniff', _('Read the destination name (sniffing)'),
			_('The core can read the site name out of a connection\'s first packet, which is what lets a rule match a domain at all. The cost is that the connection is not made until the client sends something — so anything where the server speaks first never connects: mail servers, SSH, and game servers that send their handshake first. "Automatic" turns it on only when a rule needs a domain. Turn it off if a game or a mail client will not connect.'));
		o.value('auto', _('Automatic — only when a rule needs a domain'));
		o.value('on', _('Always on'));
		o.value('off', _('Off — domain rules stop matching'));
		o.default = 'auto';

		o = s.taboption('advanced', form.Value, 'tun_name', _('TUN device name'),
			_('If you change this, update the xwrt firewall zone to match, or forwarded traffic is dropped.'));
		o.default = 'xwrt0';
		o.depends('mode', 'tun');
		o.depends('mode', 'mixed');

		o = s.taboption('advanced', form.Value, 'tun_addr', _('TUN address'));
		o.datatype = 'ip4addr';
		o.default = '198.18.0.1';
		o.depends('mode', 'tun');
		o.depends('mode', 'mixed');

		o = s.taboption('advanced', form.Value, 'tun_mtu', _('TUN MTU'));
		o.datatype = 'uinteger';
		o.default = '8500';
		o.depends('mode', 'tun');
		o.depends('mode', 'mixed');

		o = s.taboption('advanced', form.Value, 'fwmark', _('Socket mark base'),
			_('Three marks are derived from this: the core\'s own socket mark, the TPROXY mark, and the mark that steers mixed-mode UDP into the tunnel.'));
		o.default = '0x1e0';

		o = s.taboption('advanced', form.Value, 'route_table', _('Routing table'),
			_('The table that holds the TUN default route.'));
		o.datatype = 'uinteger';
		o.default = '180';

		// The form is LuCI's to build, so the stylesheet goes in beside it
		// once it exists rather than around the call.
		return m.render().then(function(form) {
			return E([], [ xwrt.style(), form ]);
		});
	}
});
