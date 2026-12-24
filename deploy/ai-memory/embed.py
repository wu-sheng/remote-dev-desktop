"""Batch local embeddings. Input and output are JSON over private pipes."""
import sys
import json

sys.path.insert(0, "/opt/ai-memory/python")
import numpy as np
import onnxruntime as ort
from tokenizers import Tokenizer

ort.disable_telemetry_events()
root = "/var/lib/ai-memory/models/"
tokenizer = Tokenizer.from_file(root + "tokenizer.json")
tokenizer.enable_truncation(max_length=256)
tokenizer.enable_padding()
options = ort.SessionOptions()
options.intra_op_num_threads = 2
session = ort.InferenceSession(root + "model_quantized.onnx", options,
                               providers=["CPUExecutionProvider"])
texts = json.load(sys.stdin)
vectors = []
for start in range(0, len(texts), 16):
    batch = tokenizer.encode_batch(texts[start:start+16])
    mask = np.array([t.attention_mask for t in batch], dtype=np.int64)
    ids = np.array([t.ids for t in batch], dtype=np.int64)
    hidden = session.run(None, {"input_ids": ids, "attention_mask": mask,
                                "token_type_ids": np.zeros_like(ids)})[0]
    pooled = (hidden * mask[:, :, None]).sum(axis=1) / mask.sum(axis=1)[:, None]
    vectors.extend(pooled.tolist())
json.dump(vectors, sys.stdout, allow_nan=False)
