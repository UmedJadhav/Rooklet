"""Deterministic synthetic lab. generate -> freeze -> evaluate (exclusive result).
The optimizer below is ours; sklearn is an independent reference, not serving code.
"""
import argparse
import hashlib
import json
import math
import os
import pathlib
import random

os.environ['OPENBLAS_NUM_THREADS'] = '1'
os.environ['OMP_NUM_THREADS'] = '1'
import numpy as np
import sklearn
from sklearn.linear_model import LogisticRegression
from sklearn.metrics import average_precision_score

ROOT = pathlib.Path(__file__).resolve().parents[2]
PLAN = json.loads((ROOT / 'models/sensor-v1/plan.json').read_text())
NAMES = ['temperature_c', 'vibration_mm_s', 'pressure_kpa']
BOUNDS = [(-40., 125.), (0., 50.), (0., 500.)]


def encode(value):
    return (json.dumps(value, sort_keys=True, separators=(',', ':'), allow_nan=False) + '\n').encode()


def digest(data):
    return hashlib.sha256(data).hexdigest()


def save(path, value, exclusive=False):
    with path.open('xb' if exclusive else 'wb') as f:
        f.write(encode(value))


def sigmoid(z):
    # Both branches remain finite even at +/-1000. No eager exp(-z) overflow.
    out = np.empty_like(np.asarray(z, dtype=float))
    positive = z >= 0
    out[positive] = 1 / (1 + np.exp(-z[positive]))
    exp = np.exp(z[~positive])
    out[~positive] = exp / (1 + exp)
    return out


def loss_gradient(x, y, w, b, l2):
    z = x @ w + b
    loss = np.mean(np.maximum(z, 0) - y * z + np.log1p(np.exp(-np.abs(z))))
    loss += l2 * np.dot(w, w) / 2
    residual = sigmoid(z) - y
    return float(loss), x.T @ residual / len(y) + l2 * w, float(np.mean(residual))


def fit(x, y, l2):
    w, b = np.zeros(x.shape[1]), 0.
    for _ in range(3000):
        _, dw, db = loss_gradient(x, y, w, b, l2)
        w -= .2 * dw
        b -= .2 * db
    return w, b


def gradient_check():
    x = np.array([[.1, -2., 3.], [1., .3, -.5], [-.7, 1.2, 0.]])
    y = np.array([0., 1., 1.])
    theta = np.array([.2, -.3, .4, -.2])
    _, dw, db = loss_gradient(x, y, theta[:3], theta[3], .1)
    finite = []
    for j in range(4):
        delta = np.zeros(4); delta[j] = 1e-6
        hi, lo = theta + delta, theta - delta
        finite.append((loss_gradient(x, y, hi[:3], hi[3], .1)[0] - loss_gradient(x, y, lo[:3], lo[3], .1)[0]) / 2e-6)
    error = float(np.max(np.abs(np.r_[dw, db] - finite)))
    assert error < PLAN['gradient_absolute_tolerance'], error
    return error


def rows(seed, start, count, time_start, shift=0., intercept=-2.):
    rng = random.Random(seed)
    data = []
    for entity in range(start, start + count):
        offset = rng.uniform(-2, 2)
        for tick in range(20):
            temp = min(125., max(-40., rng.gauss(40 + shift, 12) + offset))
            vibration = min(50., max(0., rng.gauss(5, 2)))
            pressure = min(500., max(0., rng.gauss(200, 30)))
            z = intercept + .11 * (temp - 40) + .65 * (vibration - 5) - .025 * (pressure - 200)
            probability = 1 / (1 + math.exp(-z))
            data.append({'entity': entity, 'time': time_start + tick, 'features': [temp, vibration, pressure], 'label': int(rng.random() < probability)})
    return data


def generate(out):
    out.mkdir(parents=True, exist_ok=True)
    splits = {'train': rows(90210, 0, 100, 0), 'validation': rows(90211, 100, 30, 100), 'test': rows(90212, 130, 40, 200)}
    metadata = {}
    for name, data in splits.items():
        save(out / (name + '.json'), data)
        metadata[name] = {'sha256': digest(encode(data)), 'count': len(data), 'entities': sorted({r['entity'] for r in data}), 'time_range': [min(r['time'] for r in data), max(r['time'] for r in data)]}
    save(out / 'dataset.json', {'version': 1, 'seed': 90210, 'split_seeds': [90210, 90211, 90212], 'provenance': 'Original synthetic independent Gaussian sensors, entity offset, Bernoulli logistic label; no real users or telemetry', 'license': 'Apache-2.0', 'schema': {'features': NAMES, 'bounds': BOUNDS, 'label': '0 normal / 1 anomaly', 'availability': 'All sensors observed at event time; no future features'}, 'splits': metadata, 'generator_sha256': digest(pathlib.Path(__file__).read_bytes())})


def read_split(out, name):
    raw = (out / (name + '.json')).read_bytes()
    manifest = json.loads((out / 'dataset.json').read_text())
    assert digest(raw) == manifest['splits'][name]['sha256']
    data = json.loads(raw)
    return np.array([r['features'] for r in data]), np.array([r['label'] for r in data])


def metrics(y, p, threshold):
    predicted = p >= threshold
    tp = int(np.sum(predicted & (y == 1))); fp = int(np.sum(predicted & (y == 0)))
    fn = int(np.sum(~predicted & (y == 1))); tn = len(y) - tp - fp - fn
    bins = []
    for i in range(10):
        selected = (p >= i / 10) & (p < (i + 1) / 10 if i < 9 else p <= 1)
        bins.append({'count': int(sum(selected)), 'mean_probability': float(np.mean(p[selected])) if any(selected) else None, 'observed_frequency': float(np.mean(y[selected])) if any(selected) else None})
    return {'n': len(y), 'positive': int(sum(y)), 'tp': tp, 'fp': fp, 'fn': fn, 'tn': tn, 'accuracy': (tp + tn) / len(y), 'precision': tp / max(1, tp + fp), 'recall': tp / max(1, tp + fn), 'average_precision': float(average_precision_score(y, p)), 'brier': float(np.mean((p-y)**2)), 'cost_per_event': (fp + 5 * fn) / len(y), 'calibration': bins}


def probability(bundle, x):
    return sigmoid(((x - bundle['mean']) / bundle['scale']) @ bundle['weights'] + bundle['bias'])


def freeze(out):
    if (out / 'bundle.json').exists():
        raise RuntimeError('frozen bundle exists; use a fresh reproduction directory')
    x, y = read_split(out, 'train')
    v, vy = read_split(out, 'validation')
    mean, scale = x.mean(axis=0), x.std(axis=0)
    assert np.all(scale > 0)
    x, v = (x-mean)/scale, (v-mean)/scale
    candidates = []
    for l2 in PLAN['l2_candidates']:
        w, b = fit(x, y, l2)
        for threshold in PLAN['threshold_candidates']:
            cost = metrics(vy, sigmoid(v @ w + b), threshold)['cost_per_event']
            candidates.append((cost, l2, threshold, w, b))
    cost, l2, threshold, w, b = min(candidates, key=lambda c: c[:3])
    metadata = {'dataset_sha256': digest((out / 'dataset.json').read_bytes()), 'plan_sha256': digest(encode(PLAN)), 'generator_sha256': digest(pathlib.Path(__file__).read_bytes()), 'l2': l2, 'steps': 3000, 'learning_rate': .2, 'selection': 'minimum validation FP+5*FN; lexicographic tie break', 'train_only_preprocessing': True}
    bundle = {'schema': 1, 'version': 'sensor-v1', 'features': NAMES, 'bounds': BOUNDS, 'mean': mean.tolist(), 'scale': scale.tolist(), 'weights': w.tolist(), 'bias': b, 'threshold': threshold, 'training': metadata}
    # Match mean BCE + lambda/2 ||w||²: sklearn C = 1/(n*lambda).
    reference = LogisticRegression(C=1/(len(y)*l2), solver='lbfgs', max_iter=3000, tol=1e-10).fit(x, y)
    ref = dict(bundle, weights=reference.coef_[0].tolist(), bias=float(reference.intercept_[0]))
    ref_threshold = min(PLAN['threshold_candidates'], key=lambda t: metrics(vy, sigmoid(v @ reference.coef_[0] + reference.intercept_[0]), t)['cost_per_event'])
    ref['threshold'] = ref_threshold
    save(out / 'reference.json', ref)
    save(out / 'training.json', {'gradient_max_error': gradient_check(), 'numpy': np.__version__, 'sklearn': sklearn.__version__, 'validation_cost': cost, 'reference_validation_max_probability_delta': float(np.max(np.abs(sigmoid(v@w+b) - reference.predict_proba(v)[:,1]))), 'candidates': [{'cost': c[0], 'l2': c[1], 'threshold': c[2]} for c in candidates]})
    rng = random.Random(91234)
    vectors = [mean.tolist(), [lo for lo, hi in BOUNDS], [hi for lo, hi in BOUNDS]]
    vectors += [[rng.uniform(lo, hi) for lo, hi in BOUNDS] for _ in range(100)]
    save(out / 'golden.json', [{'features': value, 'probability': float(probability(bundle, np.array([value]))[0])} for value in vectors])
    save(out / 'bundle.json', bundle, exclusive=True)
    save(out / 'freeze.json', {name: digest((out / name).read_bytes()) for name in ['bundle.json', 'reference.json', 'training.json', 'golden.json', 'dataset.json']}, exclusive=True)


def evaluate(out):
    # A filesystem fence is taken BEFORE opening heldout bytes. Failure does not
    # silently grant another look: preserve the fence and investigate explicitly.
    save(out / 'evaluation-started.json', {'frozen': digest((out / 'freeze.json').read_bytes())}, exclusive=True)
    for name, checksum in json.loads((out / 'freeze.json').read_text()).items():
        assert digest((out / name).read_bytes()) == checksum
    bundle = json.loads((out / 'bundle.json').read_text())
    ref = json.loads((out / 'reference.json').read_text())
    test, y = read_split(out, 'test')
    train, ty = read_split(out, 'train')
    majority = float(np.mean(ty) >= .5)
    result = {'bundle_sha256': digest((out / 'bundle.json').read_bytes()), 'scratch': metrics(y, probability(bundle, test), bundle['threshold']), 'reference': metrics(y, probability(ref, test), ref['threshold']), 'majority': metrics(y, np.full(len(y), majority), .5), 'rule': metrics(y, ((test[:,0] > 55) | (test[:,1] > 8)).astype(float), .5)}
    result['criteria_pass'] = result['scratch']['cost_per_event'] < min(result['majority']['cost_per_event'], result['rule']['cost_per_event']) and result['scratch']['average_precision'] >= PLAN['success_criteria']['test_average_precision_min']
    save(out / 'evaluation.json', result, exclusive=True)


def experiments(out):
    bundle = json.loads((out / 'bundle.json').read_text())
    results = {}
    for name, shift, intercept in [('control', 0, -2), ('imbalance', 0, -5), ('distribution_shift', 18, -2)]:
        data = rows(99331, 1000, 40, 1000, shift, intercept)
        x = np.array([r['features'] for r in data]); y = np.array([r['label'] for r in data])
        results[name] = metrics(y, probability(bundle, x), bundle['threshold'])
        if name == 'control':
            x[:, 0] = x[:, 0] * 1.8 + 32
            results['undeclared_fahrenheit'] = metrics(y, probability(bundle, x), bundle['threshold'])
            results['undeclared_fahrenheit']['out_of_range_rejections'] = int(sum(x[:, 0] > 125))
    save(out / 'experiments.json', results)


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('stage', choices=['generate', 'freeze', 'evaluate', 'experiments'])
    parser.add_argument('--out', type=pathlib.Path, required=True)
    args = parser.parse_args()
    globals()[args.stage](args.out)
