#!/usr/bin/env python3
"""Generate promtool fixtures from the real optional PCIe rule renderer."""

import argparse
import importlib.util
from pathlib import Path


SPEC = importlib.util.spec_from_file_location("monitoring_setup", Path(__file__).with_name("setup.py"))
setup = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(setup)
ALERT = 'ALERTS{alertname="StacklabPCIeCorrectableErrors",alertstate="firing"}'


def series(metric, values, *, host="homelab", device="0000:01:00.0", **labels):
    labels = {"job": "node-exporter", "host": host, "instance": host + ":9100", "device": device,
              "stacklab_hardware_monitoring": "true", **labels}
    encoded = ",".join(key + '="' + value + '"' for key, value in labels.items())
    return {"series": metric + "{" + encoded + "}", "values": values}


def total(values, **labels):
    return series("stacklab_pcie_errors_total", values, severity="correctable", **labels)


def typed(error, values, **labels):
    return series("stacklab_pcie_correctable_errors_total", values, error=error, **labels)


def expected(*, host="homelab", device="0000:01:00.0"):
    return [{"labels": 'ALERTS{alertname="StacklabPCIeCorrectableErrors",alertstate="firing",'
             'job="node-exporter",host="' + host + '",instance="' + host + ':9100",device="' + device
             + '",stacklab_hardware_monitoring="true",severity="warning",stacklab_monitoring="true"}', "value": 1}]


def check(when, samples):
    return {"expr": ALERT, "eval_time": when, "exp_samples": samples}


def fixture():
    return {"rule_files": ["stacklab.rules.yaml"], "evaluation_interval": "1m", "tests": [
        {"name": "Reviewed RxErr-only growth remains visible in metrics without firing", "interval": "1m",
         "input_series": [total("0+20x60"), typed("RxErr", "0+20x60"), typed("BadTLP", "0x60")],
         "promql_expr_test": [check("10m", []), check("60m", [])]},
        {"name": "A single other corrected error fires after five minutes and keeps thirty-minute recovery",
         "interval": "1m", "input_series": [total("0+20x2 61+20x57"), typed("RxErr", "0+20x60"),
                                                 typed("BadTLP", "0x2 1x57")],
         "promql_expr_test": [check("7m", []), check("8m", expected()), check("35m", expected()), check("50m", [])]},
        {"name": "Another device retains the default threshold", "interval": "1m",
         "input_series": [total("0+3x30", device="0000:03:00.0"),
                          typed("RxErr", "0+3x30", device="0000:03:00.0"),
                          total("0 1x29", device="0000:04:00.0"),
                          typed("BadTLP", "0 1x29", device="0000:04:00.0")],
         "promql_expr_test": [check("5m", []), check("10m", expected(device="0000:03:00.0"))]},
        {"name": "The same PCI address on another host is never ignored", "interval": "1m",
         "input_series": [total("0+3x30", host="other"), typed("RxErr", "0+3x30", host="other"),
                          typed("RxErr", "0+3x30")],
         "promql_expr_test": [check("10m", expected(host="other"))]},
        {"name": "Absent per-type metrics retain aggregate protection", "interval": "1m",
         "input_series": [total("0+3x30")], "promql_expr_test": [check("10m", expected())]},
        {"name": "Losing the ignored type restores aggregate protection during operation", "interval": "1m",
         "input_series": [total("0+20x30"), typed("RxErr", "0+20x5 stale _x24")],
         "promql_expr_test": [check("10m", []), check("11m", expected())]},
        {"name": "Fallback and per-type branches produce one alert with unchanged labels", "interval": "1m",
         "input_series": [total("0+3x30"), typed("BadTLP", "0+3x30")],
         "promql_expr_test": [check("10m", expected())]},
        {"name": "Counter resets alone do not become other corrected errors", "interval": "1m",
         "input_series": [total("0+20x40"), typed("RxErr", "0+20x40"), typed("BadTLP", "10x4 0x35")],
         "promql_expr_test": [check("10m", []), check("30m", [])]},
        {"name": "Multiple ignored types require every type to be present", "interval": "1m",
         "input_series": [total("0+20x30", device="0000:02:00.0"),
                          typed("RxErr", "0+20x30", device="0000:02:00.0")],
         "promql_expr_test": [check("10m", expected(device="0000:02:00.0"))]},
        {"name": "Multiple reviewed types suppress only their own errors", "interval": "1m",
         "input_series": [total("0+40x30", device="0000:02:00.0"),
                          typed("RxErr", "0+20x30", device="0000:02:00.0"),
                          typed("BadDLLP", "0+20x30", device="0000:02:00.0")],
         "promql_expr_test": [check("10m", [])]},
        {"name": "Nonfatal fatal and NVMe critical health remain active on the reviewed device", "interval": "1m",
         "input_series": [total("0+20x20"), typed("RxErr", "0+20x20"),
                          series("stacklab_pcie_errors_total", "0 0 1x18", severity="nonfatal"),
                          series("stacklab_pcie_errors_total", "0 0 1x18", severity="fatal"),
                          series("stacklab_nvme_health_passed", "0x20", device="/dev/nvme0")],
         "promql_expr_test": [check("10m", []), {
             "expr": 'count(ALERTS{alertname=~"StacklabPCIeUncorrectableErrors|StacklabNVMeHealthCritical",alertstate="firing"})',
             "eval_time": "10m", "exp_samples": [{"labels": "{}", "value": 2}]}]},
    ]}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    cfg = setup.configuration({"host_label": "homelab", "pcie_correctable_ignored_errors": {
        "0000:01:00.0": ["RxErr"], "0000:02:00.0": ["RxErr", "BadDLLP"]}})
    args.output.mkdir(parents=True, exist_ok=True)
    (args.output / "stacklab.rules.yaml").write_bytes(setup.encoded(setup.rules_for_host(setup.assets_dir(), cfg)))
    (args.output / "rules.test.yaml").write_bytes(setup.encoded(fixture()))


if __name__ == "__main__":
    main()
