#!/usr/bin/env python3
"""Read-only Bedrock availability and optional personal AWS billing snapshot."""
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone
from decimal import Decimal, InvalidOperation
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


def client(region, key):
    if not re.fullmatch(r"[a-z]{2}-[a-z]+-[0-9]+", region):
        sys.exit("Choose a commercial AWS region such as us-east-1.")

    def get(path):
        request = urllib.request.Request(
            f"https://bedrock.{region}.amazonaws.com/{path}",
            headers={"Authorization": "Bearer " + key})
        for delay in (0, 1, 3):
            time.sleep(delay)
            try:
                with urllib.request.build_opener(NoRedirect()).open(request, timeout=10) as r:
                    return json.load(r)
            except urllib.error.HTTPError as exc:
                if exc.code != 429 and exc.code < 500:
                    raise
            except OSError:
                pass
        raise OSError("Bedrock request failed")
    return get


def system_profiles(get):
    profiles, accounts = set(), set()
    params = {"type": "SYSTEM_DEFINED", "maxResults": 100}
    while True:
        page = get("inference-profiles?" + urllib.parse.urlencode(params))
        for p in page["inferenceProfileSummaries"]:
            if p["status"] == "ACTIVE":
                profiles.add(p["inferenceProfileId"])
                arn = p.get("inferenceProfileArn", "").split(":")
                if len(arn) == 6 and re.fullmatch("[0-9]{12}", arn[4]):
                    accounts.add(arn[4])
        if not page.get("nextToken"):
            return profiles, accounts
        params["nextToken"] = page["nextToken"]


def availability(model, access, profiles):
    # Agreement and entitlement alone do not imply a usable inference route.
    for field, expected, reason in [
        ("regionAvailability", "AVAILABLE", "Region unavailable"),
        ("authorizationStatus", "AUTHORIZED", "Not authorized"),
        ("entitlementAvailability", "AVAILABLE", "No entitlement"),
    ]:
        if access.get(field) != expected:
            return reason if access.get(field) else "Check incomplete"
    agreement = access.get("agreementAvailability", {}).get("status")
    if agreement != "AVAILABLE":
        return {"NOT_AVAILABLE": "No active agreement", "PENDING": "Agreement pending",
                "ERROR": "Agreement error"}.get(agreement, "Check incomplete")
    modes = model.get("inferenceTypesSupported", [])
    if "ON_DEMAND" in modes:
        return "On demand"
    if "INFERENCE_PROFILE" in modes:
        if profiles is None:
            return "Check incomplete"
        if any(p.endswith("." + model["modelId"]) for p in profiles):
            return "Inference profile"
        return "No active profile"
    return "Provisioned only" if "PROVISIONED" in modes else "No inference route"


def inspect_model(get, model, profiles):
    mid = model["modelId"]
    try:
        data = get("foundation-model-availability/" + urllib.parse.quote(mid, safe=""))
        status = availability(model, data, profiles)
    except (OSError, ValueError):
        status = "Check incomplete"
    time.sleep(0.35)  # Bound request rate even for fast responses.
    item = {"provider": model["providerName"], "name": model["modelName"],
            "id": mid, "status": status}
    if "INFERENCE_PROFILE" in model.get("inferenceTypesSupported", []):
        item["profiles"] = sorted(p for p in (profiles or []) if p.endswith("." + mid))
    return item


def summarize(credits, now):
    total = eligible = Decimal(0)
    for row in credits:
        if row["creditStatus"] != "ENABLED" or row.get("exhaustDate"):
            continue
        if not datetime.fromisoformat(row["startDate"]) <= now <= datetime.fromisoformat(row["endDate"]):
            continue
        amount = row["estimatedAmount"]
        if amount["currencyCode"] != "USD":
            raise ValueError("Unexpected currency")
        balance = Decimal(amount["currencyAmount"])
        if not balance.is_finite() or balance < 0:
            raise ValueError("Invalid amount")
        total += balance
        if {"Amazon Bedrock", "AmazonBedrockFoundationModels"} & set(row.get("applicableProductNames") or []):
            eligible += balance
    return {"aws_usd": f"{total:.2f}", "bedrock_usd": f"{eligible:.2f}"}


def personal_credits(accounts):
    # The login and key must both match the pinned AWS account. Never forward the
    # Bedrock bearer token to the CLI or use the ambient AWS credential chain.
    home = Path.home()
    expected = (home / ".config/bedrock/account-id").read_text().strip()
    if accounts != {expected}:
        raise ValueError("Account mismatch")
    env = {k: os.environ[k] for k in (
        "HOME", "PATH", "AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE",
        "AWS_LOGIN_CACHE_DIRECTORY", "AWS_PROFILE", "AWS_REGION")}
    env.update(AWS_EC2_METADATA_DISABLED="true", AWS_IGNORE_CONFIGURED_ENDPOINT_URLS="true",
               AWS_PAGER="", AWS_MAX_ATTEMPTS="1")

    def aws(*args):
        p = subprocess.run([home / ".local/opt/bedrock/bin/aws", *args, "--output", "json"],
                           env=env, capture_output=True, timeout=15, check=True)
        return json.loads(p.stdout)

    if aws("sts", "get-caller-identity", "--query", "Account") != expected:
        raise ValueError("Account mismatch")
    now = datetime.now(timezone.utc)
    data = aws("billing", "get-credits", "--account-id", expected, "--no-payer-account-flag",
               "--start-date", now.date().replace(day=1).isoformat())
    return summarize(data["credits"], now)


def main():
    key = os.getenv("AWS_BEARER_TOKEN_BEDROCK") or os.getenv("AWS_BEDROCKS_API")
    if not key:
        sys.exit("Set AWS_BEARER_TOKEN_BEDROCK or AWS_BEDROCKS_API in this shell.")
    region = os.getenv("AWS_REGION") or os.getenv("AWS_DEFAULT_REGION", "")
    get = client(region, key)
    personal = os.getenv("BEDROCK_PERSONAL") == "1" and os.getenv("AWS_PROFILE") == "default"
    snapshot = {"region": region, "personal_default": personal, "anthropic_models": 0}
    try:
        catalog = get("foundation-models")["modelSummaries"]
        if not isinstance(catalog, list) or not catalog:
            raise ValueError("Missing catalog")
        current = [m for m in catalog if m["modelLifecycle"]["status"] == "ACTIVE"]
        snapshot["anthropic_models"] = sum(m["providerName"] == "Anthropic" for m in catalog)
        try:
            profiles, accounts = system_profiles(get)
        except (OSError, ValueError, KeyError, TypeError):
            profiles, accounts = None, set()
        with ThreadPoolExecutor(max_workers=2) as pool:
            records = list(pool.map(lambda m: inspect_model(get, m, profiles), current))
        snapshot["models"] = sorted(records, key=lambda m: (m["provider"], m["name"], m["id"]))
        snapshot["connection"] = "connected"
        if personal:
            try:
                snapshot["credits"] = personal_credits(accounts)
            except (OSError, ValueError, KeyError, TypeError, InvalidOperation, subprocess.SubprocessError):
                print("AWS credit check unavailable. Verify the personal session with bedrock identity.")
    except (OSError, ValueError, KeyError, TypeError):
        snapshot["connection"] = "failed"

    snapshot["checked_at"] = datetime.now(timezone.utc).isoformat(timespec="seconds")
    folder = Path.home() / ".local/state/remote-dev-desktop"
    folder.mkdir(mode=0o700, parents=True, exist_ok=True)
    with tempfile.NamedTemporaryFile(mode="w", dir=folder, delete=False) as f:
        json.dump(snapshot, f)
    os.replace(f.name, folder / "bedrock-catalog.json")
    if snapshot["connection"] != "connected":
        sys.exit("Bedrock catalog check failed.")
    available = sum(m["status"] in ("On demand", "Inference profile") for m in records)
    print(f"Bedrock {region}: {available} of {len(records)} active entries available on demand or via profile. No inference requested.")


if __name__ == "__main__":
    main()
