import unittest
import numpy as np
from train import gradient_check, sigmoid, rows, fit, loss_gradient

class TrainingTest(unittest.TestCase):
    def test_gradient_and_extremes(self):
        self.assertLess(gradient_check(), 1e-7)
        np.testing.assert_array_equal(sigmoid(np.array([-1000., 0., 1000.])), [0., .5, 1.])
        loss, _, _ = loss_gradient(np.array([[1000.], [-1000.]]), np.array([0., 1.]), np.array([1.]), 0, .01)
        self.assertTrue(np.isfinite(loss))

    def test_reproducible_disjoint_splits(self):
        a, b = rows(1, 0, 4, 0), rows(2, 4, 2, 100)
        self.assertEqual(a, rows(1, 0, 4, 0))
        self.assertFalse({r['entity'] for r in a} & {r['entity'] for r in b})
        self.assertLess(max(r['time'] for r in a), min(r['time'] for r in b))

    def test_optimizer_reduces_loss(self):
        x = np.array([[-1.], [-2.], [1.], [2.]])
        y = np.array([0., 0., 1., 1.])
        w, b = fit(x, y, .1)
        self.assertLess(loss_gradient(x, y, w, b, .1)[0], .4)

if __name__ == '__main__':
    unittest.main()
