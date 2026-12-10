'use strict';
'require view';
'require form';
'require rpc';
'require uci';
'require ui';

const setPassword = rpc.declare({
	object: 'aigateway',
	method: 'set_password',
	params: [ 'password' ],
	reject: true
});

const issueAdminTicket = rpc.declare({
	object: 'aigateway',
	method: 'issue_admin_ticket',
	params: [],
	reject: true
});

function adminLink() {
	let host = uci.get('aigateway', 'main', 'admin_host') || '127.0.0.1';
	const port = uci.get('aigateway', 'main', 'admin_port') || '8318';
	const tls = uci.get('aigateway', 'main', 'admin_cert') && uci.get('aigateway', 'main', 'admin_key');
	const section = E('div', { class: 'cbi-section' }, [ E('h3', {}, 'AI 网关管理') ]);

	if (host === '127.0.0.1' || host === '::1') {
		section.append(E('p', {}, '管理端当前仅监听路由器的回环地址。请先将管理端绑定到可访问的局域网地址，再从此处安全打开管理页面。'));
		return section;
	}

	if (host === '0.0.0.0' || host === '::')
		host = window.location.hostname;
	if (host.includes(':') && !host.startsWith('['))
		host = '[' + host + ']';

	try {
		const url = new URL((tls ? 'https://' : 'http://') + host + ':' + port + '/');
		const button = E('button', { type: 'button', class: 'btn cbi-button cbi-button-action' }, '打开 AI 网关管理页面');
		const status = E('p', { role: 'status', 'aria-live': 'polite' });
		button.addEventListener('click', async function() {
			const tab = window.open('about:blank', '_blank');
			if (!tab) {
				status.textContent = '浏览器阻止了新窗口，请允许此路由器页面打开新窗口后重试。';
				return;
			}
			tab.opener = null;
			button.disabled = true;
			status.textContent = '正在验证 LuCI 登录会话…';
			try {
				const result = await issueAdminTicket();
				if (!result || result.ok !== true || !/^[A-Za-z0-9_-]{43}$/.test(result.ticket || ''))
					throw new Error('ticket issuance failed');
				tab.location.replace(url.href + '#luci_ticket=' + encodeURIComponent(result.ticket));
				status.textContent = '已通过 LuCI 会话认证。';
			} catch (error) {
				tab.close();
				status.textContent = 'LuCI 会话认证失败，请确认已登录并拥有 AI 网关 LuCI 权限。';
			} finally {
				button.disabled = false;
			}
		});
		section.append(E('p', {}, '通过当前 LuCI 登录会话认证，无需再次输入 AI 网关管理员密码。'), button, status);
		return section;
	} catch (error) {
		section.append(E('p', {}, '配置的管理端地址无效。'));
		return section;
	}
}

function passwordPanel() {
	const section = E('div', { class: 'cbi-section' }, [
		E('h3', {}, '管理员密码'),
		E('p', {}, '启用网关服务前，请先设置管理员密码。更改密码后，已登录的网关管理员将退出登录。')
	]);
	if (!L.hasViewPermission())
		return section;

	const password = E('input', {
		id: 'aigateway-password', type: 'password', autocomplete: 'new-password', maxlength: 1024
	});
	const confirm = E('input', {
		id: 'aigateway-password-confirm', type: 'password', autocomplete: 'new-password', maxlength: 1024
	});
	const status = E('p', { role: 'status', 'aria-live': 'polite' });
	const button = E('button', { type: 'button', class: 'btn cbi-button cbi-button-action' }, '设置管理员密码');

	button.addEventListener('click', async function() {
		const value = password.value;
		if (Array.from(value).length < 10 || /[\u0000\r\n]/.test(value) || new TextEncoder().encode(value).length > 512) {
			status.textContent = '密码至少需要 10 个字符，按 UTF-8 编码最多为 512 字节，且不能换行。';
			return;
		}
		if (value !== confirm.value) {
			status.textContent = '两次输入的密码不一致。';
			return;
		}

		button.disabled = password.disabled = confirm.disabled = true;
		password.value = confirm.value = '';
		status.textContent = '正在更新密码…';
		try {
			const result = await setPassword(value);
			if (!result || result.ok !== true)
				throw new Error('set_password failed');
			status.textContent = '管理员密码已更新。';
		} catch (error) {
			status.textContent = '更新管理员密码失败。请检查网关软件包是否已正确安装。';
		} finally {
			button.disabled = password.disabled = confirm.disabled = false;
		}
	});

	section.append(
		E('div', { class: 'cbi-value' }, [ E('label', { for: password.id, class: 'cbi-value-title' }, '新密码'), E('div', { class: 'cbi-value-field' }, password) ]),
		E('div', { class: 'cbi-value' }, [ E('label', { for: confirm.id, class: 'cbi-value-title' }, '确认密码'), E('div', { class: 'cbi-value-field' }, confirm) ]),
		button,
		status
	);
	return section;
}

return view.extend({
	load: function() {
		return uci.load('aigateway');
	},

	render: function() {
		const map = new form.Map('aigateway', 'AI 网关', '在此配置本机的网关服务。渠道、模型、密钥、用量和日志可在网关管理页面中查看和管理。');
		const settings = map.section(form.NamedSection, 'main', 'gateway', '服务设置');
		const enabled = settings.option(form.Flag, 'enabled', '启用网关');
		enabled.rmempty = false;
		enabled.default = enabled.disabled;

		function listener(prefix, hostTitle, portTitle, portDefault) {
			const host = settings.option(form.Value, prefix + '_host', hostTitle);
			host.datatype = 'ipaddr("nomask")';
			host.rmempty = false;
			host.default = '127.0.0.1';

			const port = settings.option(form.Value, prefix + '_port', portTitle);
			port.datatype = 'range(1,65535)';
			port.validate = function(sectionId, value) {
				return /^\d{1,5}$/.test(value) || '请输入 1 到 65535 之间的整数端口号。';
			};
			port.rmempty = false;
			port.default = portDefault;
			return host;
		}

		listener('api', 'API 监听地址', 'API 端口', '8317');
		const adminHost = listener('admin', '管理端监听地址', '管理端口', '8318');
		adminHost.description = '通过浏览器访问时，请使用受信任的局域网地址。如果需要通过不受信任的网络传输管理员凭据，请先配置 TLS。';

		const timezone = settings.option(form.Value, 'timezone', '时区');
		timezone.rmempty = false;
		timezone.default = 'Asia/Shanghai';
		timezone.validate = function(sectionId, value) {
			return /^[A-Za-z0-9_+-]+(?:\/[A-Za-z0-9_+-]+)*$/.test(value) || '请输入 IANA 时区名称，例如 Asia/Shanghai。';
		};

		const logDays = settings.option(form.Value, 'log_max_age_days', '日志明细保留天数');
		logDays.description = '留空沿用管理页面的设置。填写 0 可关闭按天数清理。';
		logDays.validate = function(sectionId, value) {
			const text = (value || '').trim();
			return (!text || (/^[0-9]+$/.test(text) && Number(text) <= 365)) || '请输入 0 到 365 的整数。';
		};

		const logSize = settings.option(form.Value, 'log_max_bytes', '日志明细存储上限');
		logSize.description = '留空沿用管理页面的设置。可输入字节数，或使用 1024 进制的 K、M、G 后缀，例如 1M。';
		logSize.validate = function(sectionId, value) {
			const text = (value || '').trim();
			if (!text)
				return true;
			const match = /^([0-9]+)([KMG]?)$/i.exec(text);
			const multiplier = match && ({ K: 1024, M: 1048576, G: 1073741824 }[match[2].toUpperCase()] || 1);
			const bytes = match && Number(match[1]) * multiplier;
			return (Number.isSafeInteger(bytes) && bytes > 0) || '请输入正整数字节数，可加 K、M 或 G 后缀。';
		};

		function tlsPath(name, title, other) {
			const option = settings.option(form.Value, name, title);
			option.description = '选填，填写路由器上的绝对路径。须同时填写 TLS 证书和私钥的路径才能启用 HTTPS。';
			option.validate = function(sectionId, value) {
				if (value && !/^\/[^\r\n]+$/.test(value))
					return '请输入文件的绝对路径。';
				const peer = map.lookupOption(other, sectionId)[0];
				return (!!value === !!peer.formvalue(sectionId)) || '请同时填写 TLS 证书和私钥的路径，或将两项都留空。';
			};
		}

		tlsPath('admin_cert', '管理端 TLS 证书', 'admin_key');
		tlsPath('admin_key', '管理端 TLS 私钥', 'admin_cert');

		return map.render().then(function(node) {
			const page = E('div');
			page.append(adminLink(), node, passwordPanel());
			return page;
		});
	}
});
