"""Migration, preservation, and host-file lifecycle checks for monitoring setup."""

import importlib.util
import json
import os
from pathlib import Path
import pwd
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

import yaml

SPEC = importlib.util.spec_from_file_location("monitoring_setup", Path(__file__).with_name("setup.py"))
setup = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(setup)
ASSETS = setup.assets_dir()


class SetupTests(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory(prefix="stacklab-monitoring-test-")
        self.addCleanup(self.directory.cleanup)
        self.root = Path(self.directory.name).resolve()
        self.raw = {"workspace": str(self.root / "workspace"), "state_dir": str(self.root / "state"),
                    "docker_root": "/var/lib/docker", "host_gateway": "172.30.0.1"}
        self.cfg = self.config()

    def config(self, **options):
        cfg = setup.configuration({**self.raw, **options})
        cfg["env_file"] = self.root / "etc/stacklab-monitoring.env"
        cfg["dropin"] = self.root / "etc/systemd/90-monitoring.conf"
        return cfg

    def persist(self, files):
        for path, data in files.items():
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(data)

    def existing(self):
        self.cfg = self.config(mode="existing", metrics_url="http://172.30.0.1:8080/metrics")
        compose = {"name": "monitoring", "services": {
            "prometheus": {"image": "prom/prometheus:existing", "networks": ["monitoring"],
                           "command": ["--storage.tsdb.retention.time=90d"], "volumes": ["history:/prometheus"]},
            "grafana": {"image": "grafana/grafana:existing", "environment": {"GF_AUTH_ANONYMOUS_ENABLED": "false"},
                        "volumes": ["grafana_state:/var/lib/grafana"], "labels": {"custom.routing": "preserve"}},
            "alertmanager": {"image": "example/alertmanager:existing"}},
            "networks": {"monitoring": {}, "proxy": {"external": True}},
            "volumes": {"history": {"name": "old-history"}, "grafana_state": {}}}
        prom = {"global": {"scrape_interval": "30s"}, "rule_files": ["/etc/prometheus/rules/*.yml"],
                "alerting": {"alertmanagers": [{"static_configs": [{"targets": ["alertmanager:9093"]}]}]},
                "scrape_configs": [{"job_name": "stock", "static_configs": [{"targets": ["stock:8080"]}]}]}
        self.persist({self.cfg["compose_file"]: setup.encoded(compose), self.cfg["prometheus_config"]: setup.encoded(prom)})
        return compose, prom

    def test_preview_is_read_only_and_standalone_works_with_loopback(self):
        files = setup.build_plan(self.cfg, ASSETS)
        self.assertFalse(self.cfg["workspace"].exists())
        self.assertNotIn(self.cfg["token"], files)
        model = yaml.safe_load(files[self.cfg["compose_file"]])
        for service in model["services"].values():
            self.assertEqual(service["network_mode"], "host")
            self.assertNotIn("ports", service)
        self.assertEqual(model["services"]["grafana"]["environment"]["GF_SERVER_HTTP_ADDR"], "127.0.0.1")
        jobs = yaml.safe_load(files[self.cfg["prometheus_config"]])["scrape_configs"]
        self.assertEqual(jobs[-1]["static_configs"][0]["targets"], ["127.0.0.1:8080"])
        self.assertIn(f'EnvironmentFile={self.cfg["env_file"]}\n'.encode(), files[self.cfg["dropin"]])

    def test_filesystem_warning_overrides_keep_default_and_critical_protection(self):
        cfg = self.config(filesystem_warning_thresholds={"/mnt/storage": 0.10})
        files = setup.build_plan(cfg, ASSETS)
        rules = yaml.safe_load(files[cfg["prometheus_config"].parent / "stacklab.rules.yaml"])
        by_name = {r.get("alert"): r for g in rules["groups"] for r in g["rules"]}
        warning = by_name["StacklabHostFilesystemSpaceLow"]["expr"]
        self.assertIn('mountpoint!="/mnt/storage"', warning)
        self.assertIn('mountpoint="/mnt/storage"', warning)
        self.assertIn('< 0.15', warning)
        self.assertIn('< 0.1', warning)
        self.assertNotIn('/mnt/storage', by_name["StacklabHostFilesystemSpaceCritical"]["expr"])
        dashboard = json.loads(files[cfg["dashboard_dir"] / "Homelab/stacklab-overview.json"])
        capacity_panels = [p for p in dashboard["panels"] if p["title"] in {
            "Filesystem space used", "Filesystem space used — current"}]
        self.assertEqual(len(capacity_panels), 2)
        for panel in capacity_panels:
            self.assertEqual(panel["fieldConfig"]["defaults"]["thresholds"]["steps"][1]["value"], 85)
            override, = panel["fieldConfig"]["overrides"]
            self.assertEqual(override["matcher"], {"id": "byName", "options": "/mnt/storage"})
            self.assertEqual([step["value"] for step in override["properties"][0]["value"]["steps"]], [None, 90, 95])
        self.persist(files)
        self.assertEqual(files, setup.build_plan(cfg, ASSETS))
        for value in [None, {"relative": 0.1}, {"/data": 0.05}, {"/data": True}, {"/data": float("nan")}, {"/data": 1}]:
            with self.subTest(value=value), self.assertRaises(ValueError):
                self.config(filesystem_warning_thresholds=value)

    def test_hardware_collection_is_opt_in_with_persistent_target_expectation(self):
        files = setup.build_plan(self.cfg, ASSETS)
        node = yaml.safe_load(files[self.cfg["compose_file"]])["services"]["node-exporter"]
        self.assertNotIn("--collector.textfile", node["command"])
        cfg = self.config(hardware_monitoring=True)
        files = setup.build_plan(cfg, ASSETS)
        node = yaml.safe_load(files[cfg["compose_file"]])["services"]["node-exporter"]
        self.assertIn("--collector.textfile.directory=/host/var/lib/node_exporter/textfile_collector", node["command"])
        self.assertFalse(node.get("privileged", False))
        jobs = yaml.safe_load(files[cfg["prometheus_config"]])["scrape_configs"]
        by_name = {j["job_name"]: j for j in jobs}
        self.assertEqual(by_name["node-exporter"]["static_configs"][0]["labels"]["stacklab_hardware_monitoring"], "true")
        self.assertNotIn("stacklab_hardware_monitoring", by_name["stacklab"]["static_configs"][0]["labels"])
        self.persist(files)
        self.assertEqual(files, setup.build_plan(cfg, ASSETS))
        for value in ["true", 1, None]:
            with self.subTest(value=value), self.assertRaises(ValueError):
                self.config(hardware_monitoring=value)

    def test_pcie_exception_changes_only_scoped_correctable_rule_and_preserves_existing_setup(self):
        self.existing()
        cfg = self.config(mode="existing", metrics_url="http://172.30.0.1:8080/metrics", host_label="homelab",
                          filesystem_warning_thresholds={"/mnt/storage": 0.1})
        original = setup.build_plan(cfg, ASSETS, adopt=True)
        self.persist(original)
        cfg = self.config(mode="existing", metrics_url="http://172.30.0.1:8080/metrics", host_label="homelab",
                          filesystem_warning_thresholds={"/mnt/storage": 0.1},
                          pcie_correctable_ignored_errors={"0000:01:00.0": ["RxErr"]})
        updated = setup.build_plan(cfg, ASSETS)
        rule_path = cfg["prometheus_config"].parent / "stacklab.rules.yaml"
        self.assertEqual({path for path in original if original[path] != updated[path]}, {rule_path})
        old_rules = yaml.safe_load(original[rule_path])
        new_rules = yaml.safe_load(updated[rule_path])
        for old_group, new_group in zip(old_rules["groups"], new_rules["groups"]):
            for old_rule, new_rule in zip(old_group["rules"], new_group["rules"]):
                if old_rule.get("alert") == "StacklabPCIeCorrectableErrors":
                    self.assertEqual(new_rule["for"], "5m")
                    self.assertEqual(new_rule["keep_firing_for"], "30m")
                    self.assertEqual(new_rule["labels"], old_rule["labels"])
                    self.assertIn('host="homelab",device="0000:01:00.0",error="RxErr"', new_rule["expr"])
                    self.assertIn('host="homelab",device="0000:01:00.0",error!="RxErr"', new_rule["expr"])
                    self.assertIn("unless on (host, instance, device)", new_rule["expr"])
                else:
                    self.assertEqual(old_rule, new_rule)
        self.persist(updated)
        self.assertEqual(updated, setup.build_plan(cfg, ASSETS))

    def test_rules_only_helper_is_read_only_and_default_rules_are_unchanged(self):
        cfg = self.config()
        with patch.object(setup, "run", side_effect=AssertionError("rule rendering must not run commands")):
            rendered = setup.rules_for_host(ASSETS, cfg)
        self.assertEqual(rendered, setup.load_yaml(ASSETS / "stacklab.rules.yaml"))
        self.assertFalse(cfg["workspace"].exists())
        cfg = self.config(host_label="homelab", pcie_correctable_ignored_errors={"0000:01:00.0": ["RxErr"]})
        rules = setup.rules_for_host(ASSETS, cfg)
        targets = [rule for group in rules["groups"] for rule in group["rules"]
                   if rule.get("record") == "stacklab_monitoring_expected_target"]
        self.assertTrue(targets)
        self.assertTrue(all(rule["labels"]["host"] == "homelab" for rule in targets))
        self.assertFalse(cfg["workspace"].exists())

    def test_pcie_exception_configuration_requires_exact_safe_identities(self):
        for value in [None, [], {"01:00.0": ["RxErr"]}, {"0000:01:20.0": ["RxErr"]},
                      {"0000:01:00.8": ["RxErr"]}, {"0000:01:00.0\"}": ["RxErr"]},
                      {"0000:01:00.0": []}, {"0000:01:00.0": "RxErr"},
                      {"0000:01:00.0": ["RxErr", "RxErr"]}, {"0000:01:00.0": [None]},
                      {"0000:01:00.0": ["Rx.*"]}, {"0000:01:00.0": ["RxErr\"}"]}]:
            with self.subTest(value=value), self.assertRaises(ValueError):
                self.config(pcie_correctable_ignored_errors=value)
        cfg = self.config(host_label='host"quoted',
                          pcie_correctable_ignored_errors={"0000:01:00.0": ["RxErr", "BadDLLP"]})
        rule = next(rule for group in setup.rules_for_host(ASSETS, cfg)["groups"] for rule in group["rules"]
                    if rule.get("alert") == "StacklabPCIeCorrectableErrors")
        self.assertIn('host=' + json.dumps('host"quoted'), rule["expr"])
        self.assertIn("and on (host, instance, device)", rule["expr"])
        self.assertIn('error!="BadDLLP",error!="RxErr"', rule["expr"])

    def test_repeat_and_git_only_migration_preserve_config_without_secret_state(self):
        first = setup.build_plan(self.cfg, ASSETS)
        self.persist(first)
        self.assertEqual(first, setup.build_plan(self.cfg, ASSETS))
        self.assertFalse(self.cfg["receipt"].exists())
        self.assertFalse(self.cfg["token"].exists())
        moved = self.root / "migrated-workspace"
        shutil.copytree(self.cfg["workspace"], moved)
        migrated = self.config(workspace=str(moved), state_dir=str(self.root / "new-state"),
                               host_label="new-server", prometheus_listen="127.0.0.1:19090")
        files = setup.build_plan(migrated, ASSETS)
        compose = yaml.safe_load(files[migrated["compose_file"]])
        mounts = compose["services"]["prometheus"]["volumes"]
        self.assertIn(setup.bind(migrated["token"], "/run/secrets/stacklab-metrics-token"), mounts)
        jobs = yaml.safe_load(files[migrated["prometheus_config"]])["scrape_configs"]
        self.assertEqual(jobs[0]["static_configs"][0]["targets"], ["127.0.0.1:19090"])
        self.assertEqual(jobs[-1]["static_configs"][0]["labels"]["host"], "new-server")

    def test_existing_stack_preserves_unrelated_services_volumes_jobs_and_alerts(self):
        before_compose, before_prom = self.existing()
        files = setup.build_plan(self.cfg, ASSETS)
        after_compose = yaml.safe_load(files[self.cfg["compose_file"]])
        after_prom = yaml.safe_load(files[self.cfg["prometheus_config"]])
        for key in ("networks", "volumes"):
            self.assertEqual(before_compose[key], after_compose[key])
        for name in ("grafana", "alertmanager"):
            self.assertEqual(before_compose["services"][name], after_compose["services"][name])
        self.assertEqual(before_compose["services"]["prometheus"]["command"], after_compose["services"]["prometheus"]["command"])
        for key in ("global", "alerting"):
            self.assertEqual(before_prom[key], after_prom[key])
        self.assertEqual(after_prom["rule_files"], before_prom["rule_files"] + [setup.RULE_PATH])
        self.assertEqual(before_prom["scrape_configs"][0], after_prom["scrape_configs"][0])
        self.persist(files)
        self.assertEqual(files, setup.build_plan(self.cfg, ASSETS))

    def test_rules_follow_host_label_and_do_not_duplicate_existing_glob(self):
        self.existing()
        prom = setup.load_yaml(self.cfg["prometheus_config"])
        prom["rule_files"].append("/etc/prometheus/*.yaml")
        self.cfg["prometheus_config"].write_bytes(setup.encoded(prom))
        self.cfg["host_label"] = 'new-host"with-quote'
        files = setup.build_plan(self.cfg, ASSETS)
        rules = yaml.safe_load(files[self.cfg["prometheus_config"].parent / "stacklab.rules.yaml"])
        records = [r for g in rules["groups"] for r in g["rules"] if "record" in r]
        self.assertEqual({r["labels"]["job"] for r in records}, set(setup.JOBS))
        self.assertTrue(all(r["labels"]["host"] == self.cfg["host_label"] for r in records))
        self.assertEqual(yaml.safe_load(files[self.cfg["prometheus_config"]])["rule_files"], prom["rule_files"])
        mounts = yaml.safe_load(files[self.cfg["compose_file"]])["services"]["prometheus"]["volumes"]
        self.assertIn(setup.bind(self.cfg["prometheus_config"].parent / "stacklab.rules.yaml", setup.RULE_PATH), mounts)

    def test_conflicting_jobs_and_exporters_require_explicit_adoption(self):
        compose, prom = self.existing()
        prom["scrape_configs"].append({"job_name": "stacklab", "static_configs": []})
        self.cfg["prometheus_config"].write_bytes(setup.encoded(prom))
        with self.assertRaisesRegex(ValueError, "adopt-existing"):
            setup.build_plan(self.cfg, ASSETS)
        compose["services"]["cadvisor"] = {"image": "custom/cadvisor:old"}
        self.cfg["compose_file"].write_bytes(setup.encoded(compose))
        with self.assertRaisesRegex(ValueError, "adopt-existing"):
            setup.build_plan(self.cfg, ASSETS)
        files = setup.build_plan(self.cfg, ASSETS, adopt=True)
        self.assertEqual(len([j for j in yaml.safe_load(files[self.cfg["prometheus_config"]])["scrape_configs"] if j["job_name"] == "stacklab"]), 1)

    def test_rejects_invalid_and_secret_bearing_configuration(self):
        for change in ({"metrics_url": "http://user:password@example.test/metrics"},
                       {"metrics_url": "http://example.test/metrics?token=example"},
                       {"state_dir": str(self.cfg["workspace"] / "secret")},
                       {"workspace": '/tmp/quote"injection'}, {"systemd_unit": "../other.service"},
                       {"grafana_listen": "localhost:3000"}, {"node_exporter_port": 0},
                       {"unexpected": True}):
            with self.subTest(change=change), self.assertRaises(ValueError):
                setup.configuration({**self.raw, **change})

    def test_existing_mode_rejects_unreachable_loopback(self):
        self.existing()
        self.cfg["metrics_url"] = "http://127.0.0.1:8080/metrics"
        with self.assertRaisesRegex(ValueError, "loopback"):
            setup.build_plan(self.cfg, ASSETS)

    def test_verification_uses_prometheus_network_without_reading_token(self):
        cfg = self.config(mode="existing", metrics_url="http://host.docker.internal:8080/metrics")
        calls = []

        def query(_cfg, *args, **kwargs):
            calls.append(args)
            if args[-1].endswith("/targets"):
                return json.dumps({"data": {"activeTargets": [
                    {"health": "up", "labels": {"job": job, "host": cfg["host_label"]}} for job in setup.JOBS]}})
            if args[-1].endswith("/rules"):
                return json.dumps({"data": {"groups": [{"name": setup.RULE_GROUP, "rules": [{"health": "ok"}]}]}})
            return json.dumps({"data": {"result": [{"metric": {"__name__": "stacklab_build_info"}}]}})

        with patch.object(setup, "compose_command", side_effect=query):
            setup.verify(cfg)
        self.assertFalse(cfg["token"].exists())
        self.assertTrue(all(call[:3] == ("exec", "-T", "prometheus") for call in calls))
        self.assertNotIn("Authorization", str(calls))

    def test_verification_rejects_missing_or_broken_rules(self):
        for groups in ([], [{"name": setup.RULE_GROUP, "rules": [{"health": "err"}]}]):
            def query(_cfg, *args, **kwargs):
                if args[-1].endswith("/targets"):
                    return json.dumps({"data": {"activeTargets": [
                        {"health": "up", "labels": {"job": job, "host": self.cfg["host_label"]}} for job in setup.JOBS]}})
                if args[-1].endswith("/rules"):
                    return json.dumps({"data": {"groups": groups}})
                return json.dumps({"data": {"result": [{}]}})
            with self.subTest(groups=groups), patch.object(setup, "compose_command", side_effect=query):
                with self.assertRaisesRegex(ValueError, "Infrastructure alert rules"):
                    setup.verify(self.cfg)

    def test_verification_rejects_exporters_from_another_host(self):
        response = json.dumps({"data": {"activeTargets": [
            {"health": "up", "labels": {"job": job, "host": "different-host"}} for job in setup.JOBS]}})
        with patch.object(setup, "compose_command", return_value=response), self.assertRaisesRegex(ValueError, "Waiting for UP"):
            setup.verify(self.cfg)

    @unittest.skipUnless(shutil.which("docker"), "Docker Compose CLI is unavailable")
    def test_generated_compose_is_valid(self):
        files = setup.build_plan(self.cfg, ASSETS)
        candidate = self.root / "compose.yaml"
        candidate.write_bytes(files[self.cfg["compose_file"]])
        subprocess.run([*setup.compose_prefix(), "--project-directory", str(self.cfg["compose_file"].parent),
                        "-f", str(candidate), "config", "--quiet"], check=True, capture_output=True)


@unittest.skipUnless(sys.platform == "linux" and os.geteuid() == 0, "host-file lifecycle checks run as root in an isolated Linux test environment")
class HostLifecycleTests(SetupTests):
    def setUp(self):
        super().setUp()
        self.cfg = self.config(service_user="daemon")
        self.calls = []

    def fake_run(self, *args, **kwargs):
        self.calls.append(args)
        if args[-2:] == ("version", "--short"):
            return "2.26.1\n"
        if args[:2] == ("systemctl", "show"):
            return self.cfg["service_user"] + "\n"
        if args[0] == "cp":
            shutil.copy2(args[-2], args[-1])
        return ""

    def test_apply_twice_preserves_token_inode_and_does_not_restart(self):
        with patch.object(setup, "run", side_effect=self.fake_run):
            setup.apply(self.cfg, setup.build_plan(self.cfg, ASSETS))
            token = self.cfg["token"].read_bytes()
            inode = self.cfg["token"].stat().st_ino
            self.calls.clear()
            setup.apply(self.cfg, setup.build_plan(self.cfg, ASSETS))
        self.assertEqual(token, self.cfg["token"].read_bytes())
        self.assertEqual(inode, self.cfg["token"].stat().st_ino)
        self.assertEqual(self.cfg["token"].stat().st_mode & 0o777, 0o440)
        self.assertEqual(self.cfg["token"].stat().st_uid, pwd.getpwnam("daemon").pw_uid)
        self.assertEqual(self.cfg["token"].stat().st_gid, 65534)
        self.assertFalse(any(call[:2] == ("systemctl", "restart") for call in self.calls))
        for path in self.cfg["workspace"].rglob("*"):
            if path.is_file():
                self.assertNotIn(token.strip(), path.read_bytes())

    def test_failed_restart_restores_existing_files_and_removes_new_secret(self):
        files = setup.build_plan(self.cfg, ASSETS)
        old_env = (setup.MANAGED + "OLD=preserved\n").encode()
        self.persist({self.cfg["env_file"]: old_env})
        failed = False

        def restart_failure(*args, **kwargs):
            nonlocal failed
            if args[:2] == ("systemctl", "restart") and not failed:
                failed = True
                raise subprocess.CalledProcessError(1, args)
            return self.fake_run(*args, **kwargs)

        with patch.object(setup, "run", side_effect=restart_failure), self.assertRaises(subprocess.CalledProcessError):
            setup.apply(self.cfg, files)
        self.assertEqual(self.cfg["env_file"].read_bytes(), old_env)
        self.assertFalse(self.cfg["token"].exists())
        self.assertFalse(self.cfg["compose_file"].exists())
        self.assertEqual(len(list((self.cfg["state_dir"] / "monitoring/backups").glob("*/restore.json"))), 1)

    def test_rule_only_update_recreates_prometheus_single_file_bind(self):
        files = setup.build_plan(self.cfg, ASSETS)
        with patch.object(setup, "run", side_effect=self.fake_run):
            setup.apply(self.cfg, files)
            rule_file = self.cfg["prometheus_config"].parent / "stacklab.rules.yaml"
            rules = yaml.safe_load(files[rule_file])
            rules["groups"][0]["rules"][3]["for"] = "3m"
            files[rule_file] = setup.encoded(rules)
            with patch.object(setup, "deploy_stack") as deploy:
                setup.apply(self.cfg, files, deploy=True)
                deploy.assert_called_once_with(self.cfg, recreate=["prometheus"])

    def test_token_symlink_is_rejected_before_any_write(self):
        files = setup.build_plan(self.cfg, ASSETS)
        victim = self.root / "untouched"
        victim.write_text("preserve me")
        self.cfg["token"].parent.mkdir(parents=True)
        self.cfg["token"].symlink_to(victim)
        with patch.object(setup, "run", side_effect=self.fake_run), self.assertRaisesRegex(ValueError, "symbolic link"):
            setup.apply(self.cfg, files)
        self.assertEqual(victim.read_text(), "preserve me")
        self.assertFalse(self.cfg["compose_file"].exists())


if __name__ == "__main__":
    unittest.main()
