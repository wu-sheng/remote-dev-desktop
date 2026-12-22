import importlib.util
import unittest
from datetime import datetime, timezone
from pathlib import Path
from unittest.mock import patch


spec = importlib.util.spec_from_file_location("check_bedrock", Path(__file__).with_name("check-bedrock.py"))
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)


class BedrockTest(unittest.TestCase):
    def test_routes(self):
        access = dict(regionAvailability="AVAILABLE", authorizationStatus="AUTHORIZED",
                      entitlementAvailability="AVAILABLE", agreementAvailability={"status": "AVAILABLE"})
        model = dict(modelId="provider.model", inferenceTypesSupported=["INFERENCE_PROFILE"])
        self.assertEqual(check.availability(model, access, None), "Check incomplete")
        self.assertEqual(check.availability(model, access, {"us.provider.model2"}), "No active profile")
        self.assertEqual(check.availability(model, access, {"us.provider.model"}), "Inference profile")
        model["inferenceTypesSupported"] = ["PROVISIONED"]
        self.assertEqual(check.availability(model, access, set()), "Provisioned only")
        model["inferenceTypesSupported"] = ["ON_DEMAND"]
        self.assertEqual(check.availability(model, access, set()), "On demand")
        access["agreementAvailability"] = {"status": "NOT_AVAILABLE"}
        self.assertEqual(check.availability(model, access, set()), "No active agreement")
        access["regionAvailability"] = "NOT_AVAILABLE"
        self.assertEqual(check.availability(model, access, set()), "Region unavailable")

    def test_profile_pages(self):
        pages = iter([
            {"nextToken": "next", "inferenceProfileSummaries": [
                dict(status="ACTIVE", inferenceProfileId="us.a",
                     inferenceProfileArn="arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.a")]},
            {"inferenceProfileSummaries": [dict(status="INACTIVE", inferenceProfileId="us.b"),
                                            dict(status="ACTIVE", inferenceProfileId="global.a")]},
        ])
        self.assertEqual(check.system_profiles(lambda _: next(pages)), ({"global.a", "us.a"}, {"123456789012"}))

    @patch.object(check.time, "sleep")
    def test_incomplete_check(self, _):
        def offline(path):
            raise OSError("sensitive details")
        model = dict(modelId="p.a", providerName="p", modelName="a")
        result = check.inspect_model(offline, model, set())
        self.assertEqual(result, dict(id="p.a", provider="p", name="a", status="Check incomplete"))

    def test_estimates(self):
        grant = dict(creditStatus="ENABLED", startDate="2026-01-01T00:00:00+00:00",
                     endDate="2026-12-31T23:59:59+00:00",
                     estimatedAmount=dict(currencyCode="USD", currencyAmount="7.21"),
                     applicableProductNames=["Amazon Bedrock", "AmazonBedrockFoundationModels"])
        grants = [grant, dict(grant, applicableProductNames=[]), dict(grant, creditStatus="DISABLED"),
                  dict(grant, endDate="2026-02-01T00:00:00+00:00"), dict(grant, exhaustDate="2026-03-01")]
        self.assertEqual(check.summarize(grants, datetime(2026, 6, 1, tzinfo=timezone.utc)),
                         {"aws_usd": "14.42", "bedrock_usd": "7.21"})
