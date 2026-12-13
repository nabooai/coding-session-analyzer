from analyzer.project import normalize_project


def test_cowork_sessions_are_one_project():
    assert normalize_project("/sessions/charming-quirky-rubin") == "cowork"
    assert normalize_project("/sessions/charming-quirky-rubin/mnt/.skills") == "cowork"
    assert normalize_project("/sessions/charming-quirky-rubin/mnt/.remote-plugins/plugin_01") == "cowork"
    assert normalize_project(
        "/Users/me/Library/Application Support/Claude/local-agent-mode-sessions/a1/o1/local_x/outputs") == "cowork"
    assert normalize_project(
        "C:\\Users\\me\\AppData\\Roaming\\Claude\\local-agent-mode-sessions\\a1\\o1\\local_x\\outputs") == "cowork"


def test_paths_that_only_look_like_cowork_keep_their_name():
    assert normalize_project("/sessions/ledger") == "ledger"
    assert normalize_project("/srv/sessions/calm-quiet-otter") == "calm-quiet-otter"
    assert normalize_project("/Users/me/Git/local-agent-mode-sessions") == "local-agent-mode-sessions"


def test_a_folder_mounted_into_cowork_keeps_its_name():
    assert normalize_project("/sessions/charming-quirky-rubin/mnt/ledger") == "ledger"
    assert normalize_project("/sessions/charming-quirky-rubin/mnt/ledger/server") == "ledger"
