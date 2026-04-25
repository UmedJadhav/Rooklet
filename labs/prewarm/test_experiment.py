import unittest
from experiment import trace, replay, train, propose

class ExperimentTests(unittest.TestCase):
    def test_chronology_and_reproduction(self):
        rows = trace(100,'regular')
        self.assertEqual(rows, trace(100,'regular'))
        for r in rows:
            self.assertLessEqual(r['available_at'],r['t'])
            if not r['missing']:
                self.assertLess(r['profile_observed_at'],r['t'])
        train_rows = [r for r in rows if r['split']=='train']
        tests = [r for r in rows if r['split']=='test']
        self.assertLess(max(r['t'] for r in train_rows)+10,min(r['t'] for r in tests))
    def test_capacity_and_denominator(self):
        rows=trace(100,'burst')
        model=train([r for r in rows if r['split']=='train'])
        result=replay(rows,'ttl',model,1)
        self.assertEqual(result['offered'],result['completed']+result['rejected'])
        self.assertGreater(result['rejected'],0)
        self.assertGreater(result['unused_warms'],0)
        self.assertGreater(result['idle_mib_seconds'],0)
    def test_missing_and_unseen_size_fallback(self):
        rows=trace(100,'regular')
        model=train([r for r in rows if r['split']=='train'])
        r=dict(rows[-1],missing=True)
        self.assertFalse(propose('learned',r,model))
        r=dict(rows[-1],size=12000000)
        self.assertFalse(propose('learned',r,model))


class AccountingTests(unittest.TestCase):
    def test_idle_and_cold_accounting(self):
        rows=[dict(t=t,tenant='a',artifact='a',size=1000,oracle_compile_ms=100,missing=False,features=[1,1,1000,100,.5,120]) for t in [0,1]]
        out=replay(rows,'ttl',{},1)
        self.assertEqual(out['completed'],2)
        self.assertEqual(out['warm_hits'],1)
        self.assertEqual(out['compile_ms'],100)
        self.assertEqual(out['unused_warms'],1)
        self.assertAlmostEqual(out['idle_mib_seconds'],(10+.88)*128)
        self.assertAlmostEqual(out['total_cost']-out['predictions_ms'],249.264)


class TenantReservationTests(unittest.TestCase):
    @staticmethod
    def row(t, artifact='a', tenant='same'):
        return dict(t=t, tenant=tenant, artifact=artifact, size=100,
                    oracle_compile_ms=100, missing=False,
                    features=[1, 1, 100, 100, .5, 120])

    def test_idle_reservation_blocks_second_artifact(self):
        out = replay([self.row(0), self.row(1, 'b')], 'ttl', {}, 1)
        self.assertEqual((out['offered'], out['completed'], out['rejected']), (2, 1, 1))
        self.assertEqual(out['hard_rejections'], 1)
        self.assertEqual(out['sla_misses'], 1)
        self.assertEqual(out['warm_hits'], 0)
        self.assertEqual(out['compile_ms'], 100)
        self.assertEqual(out['unused_warms'], 1)
        self.assertEqual(out['idle_mib_seconds'], 10 * 128)
        # 100 extra latency + 10 compilation + 128 idle + 5000 rejection.
        self.assertAlmostEqual(out['total_cost'] - out['predictions_ms'], 5238)

    def test_expiry_releases_reservation(self):
        for second, expected in [(10.119, (1, 1)), (10.12, (2, 0))]:
            with self.subTest(second=second):
                out = replay([self.row(0), self.row(second, 'b')], 'ttl', {}, 1)
                self.assertEqual((out['completed'], out['rejected']), expected)
                if second == 10.12:
                    self.assertEqual(out['compile_ms'], 200)
                    self.assertEqual(out['idle_mib_seconds'], 20 * 128)
                    self.assertAlmostEqual(out['total_cost'] - out['predictions_ms'], 476)

    def test_no_retention_releases_on_completion(self):
        out = replay([self.row(0), self.row(1, 'b')], 'none', {}, 1)
        self.assertEqual((out['completed'], out['rejected']), (2, 0))
        self.assertEqual(out['idle_mib_seconds'], 0)
        self.assertAlmostEqual(out['total_cost'] - out['predictions_ms'], 220)

    def test_same_artifact_reuses_idle_slot_but_not_busy_slot(self):
        warm = replay([self.row(0), self.row(1)], 'ttl', {}, 1)
        self.assertEqual((warm['completed'], warm['rejected'], warm['warm_hits']), (2, 0, 1))
        self.assertAlmostEqual(warm['total_cost'] - warm['predictions_ms'], 249.264)
        busy = replay([self.row(0), self.row(.05)], 'ttl', {}, 1)
        self.assertEqual((busy['completed'], busy['rejected'], busy['warm_hits']), (1, 1, 0))

    def test_same_artifact_name_does_not_share_between_tenants(self):
        out = replay([self.row(0), self.row(1, tenant='other')], 'ttl', {}, 1)
        self.assertEqual((out['completed'], out['rejected'], out['warm_hits']), (2, 0, 0))
        self.assertEqual(out['compile_ms'], 200)

    def test_oversize_cannot_bypass_bound_through_hit(self):
        invalid = self.row(1)
        invalid['size'] = 11 * 1024 * 1024
        out = replay([self.row(0), invalid], 'ttl', {}, 1)
        self.assertEqual((out['completed'], out['rejected'], out['warm_hits']), (1, 1, 0))


if __name__ == '__main__':
    unittest.main()
