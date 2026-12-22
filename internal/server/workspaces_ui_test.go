package server

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Workspaces in the Channels app under node with channels_ui_test's fake
// DOM: the rail (one tile per workspace, the other ones' new messages),
// the sidebar, All unreads, Threads, ⌘K and moving narrowed to the
// workspace on view, switching it, a channel of another workspace opening
// its workspace, and a new channel going to the workspace's first project.
func TestChannelsWorkspaces(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	js, err := webFS.ReadFile("web/channels/channels.js")
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "channels.js")
	if err := os.WriteFile(src, js, 0o600); err != nil {
		t.Fatal(err)
	}
	prelude := channelsAppScript[:strings.Index(channelsAppScript, "// Sloppy direct eval")]
	out, err := exec.Command(node, "-e", prelude+workspacesUIScript, "--", src).CombinedOutput()
	if err != nil || len(strings.TrimSpace(string(out))) > 0 {
		t.Fatalf("workspaces UI: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}

const workspacesUIScript = `
const { chat } = eval(src.replace("'use strict';", '') + '\n;({ chat })');

(async () => {
const wsData = {
  projects: [{ id: 1, name: 'Assistant', workspace: 'Work' }, { id: 3, name: 'Private', workspace: 'Private' }, { id: 2, name: 'Api', workspace: 'Work' }],
  channels: [
    { id: 10, name: 'impl', workspace: 'Work', notify: 'default', unread: 1, hard: 0, slack: '' },
    { id: 11, name: 'garden', workspace: 'Private', notify: 'default', unread: 2, hard: 2, slack: '' },
    { id: 12, name: 'money', workspace: 'Private', notify: 'default', unread: 0, hard: 0, slack: '' },
  ],
  inbox: { unread: 0, hard: 0 },
  threads: [
    { task_id: 20, title: 'Plant', channel: 'garden', parent_id: 11, workspace: 'Private', unread: 1, hard: 1, status: 'running' },
    { task_id: 21, title: 'Fix', channel: 'impl', parent_id: 10, workspace: 'Work', unread: 1, hard: 0, status: 'running' },
  ],
};
eq(workspacesOf(wsData), [{ name: 'Work', unread: 2, hard: 0 }, { name: 'Private', unread: 3, hard: 3 }], 'workspaces in project order with their counts');
eq([pickWorkspace(wsData, 'Private'), pickWorkspace(wsData, 'Gone'), pickWorkspace({ ...wsData, projects: [] }, 'Work')], ['Private', 'Work', ''], 'pick');

chat.data = { ...wsData, workspace: 'Work' };
chat.cur = { view: 'channel', id: 10, thread: 0 };
drawSidebar();
const side = ids['chat-sidebar'];
const tiles = () => side.querySelectorAll('.chat-ws');
eq(tiles().map(t => [t.querySelector('.chat-ws-tile').text, t.classList.contains('active'), t.classList.contains('unread'), t.querySelector('.chat-count')?.text || '']),
  [['W', true, false, ''], ['P', false, true, '3']], 'rail: the other workspace shows its new messages');
eq(find(side.querySelector('.chat-side-head'), x => x.tag === 'strong').text, 'Work', 'heading names the workspace');
eq(side.querySelectorAll('.chat-item').map(i => i.attrs.href), ['#/unreads', '#/threads', '#/c/inbox', '#/c/10'], 'only Work channels');
eq(sidebarEntries(chat.data)[1].unread, 1, 'Threads counts the workspace\'s');

// Switching: the open channel of the other workspace gives way to #inbox.
location.hash = '#/c/10';
await tiles()[1].fire('click');
eq([chat.data.workspace, location.hash], ['Private', '#/c/inbox'], 'switch');
drawSidebar();
eq(side.querySelectorAll('.chat-item').map(i => i.attrs.href), ['#/unreads', '#/threads', '#/c/inbox', '#/c/11', '#/c/12'], 'Private channels');
eq(tiles().map(t => t.querySelector('.chat-count')?.text || ''), ['', ''], 'Work has nothing that notifies');

// Threads and All unreads show the workspace's.
replies['GET /api/threads?view=1&workspace=Private'] = wsData.threads.filter(t => t.workspace === 'Private').map(t => ({ ...t, reply_count: 0, latest: [], root: null, last_read_id: 0 }));
const tp = await threadsPage();
eq(tp.el.querySelectorAll('.chat-thread-card').map(r => r.attrs['data-id']), [20], 'threads of the workspace, asked for by name');
replies['GET /api/channels/11/messages'] = { messages: [{ id: 5, author: 'Ana', body: 'hi', created_at: '2026-12-21T09:00:00' }], last_read_id: 0 };
calls.length = 0;
await unreadsPage();
eq(calls.map(c => c[1]), ['/api/channels/11/messages'], 'unreads of the workspace');

// ⌘K lists the other workspace's channels with its name; opening one switches to it.
const items = switcherItems(chat.data, wsData.channels, []);
eq(items.places.filter(e => e.channel).map(e => [e.id, e.workspace || '', !!e.done]), [['inbox', '', false], [11, '', false], [12, '', false], [10, 'Work', false]], 'switcher places');
location.hash = '#/c/10';
replies['GET /api/tasks/10'] = { task: { id: 10, title: 'impl', description: '', status: 'backlog' } };
replies['GET /api/channels/10/messages'] = { messages: [], last_read_id: 0 };
replies['GET /api/tasks/10/members'] = [];
await chatRoute();
eq(chat.data.workspace, 'Work', 'a channel of another workspace opens it');

// A new channel goes to the workspace's first project.
setWorkspace('Private');
newChannelDialog();
find(ids.dialog, x => x.tag === 'input').value = 'books';
find(ids.dialog, x => x.tag === 'textarea').value = '';
replies['POST /api/channels'] = { id: 41 };
calls.length = 0;
await find(ids.dialog, x => x.tag === 'button' && x.text.startsWith('Create')).fire('click');
eq(calls.filter(c => c[0] === 'POST').map(c => c[2]), [{ name: 'books', topic: '', project_id: 3 }], 'new channel in Private');

// One workspace: no rail, the heading stays Channels.
chat.data = { ...wsData, projects: [wsData.projects[0]], workspace: 'Work' };
drawSidebar();
eq([tiles().length, find(side.querySelector('.chat-side-head'), x => x.tag === 'strong').text], [0, 'Channels'], 'single workspace');
})().catch(e => fail(e.stack));
`
