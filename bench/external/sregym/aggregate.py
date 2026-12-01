"""Aggregate SREGym drill trials into results/S_sregym.json.

Reads out/<label>/trial.json (written by driver/main.go, verdicts from
internal/judge) and out/<label>/sampler.txt (per-process CPU ticks and RSS
sampled inside the kind node by trial.sh). Writes:
  trials/<label>.json      full per-second ticks + verdict + process series
  ../../../results/S_sregym.json  summary, Section 8.3 rule, compact series
Usage: python3 aggregate.py <feasibility.json> <label> [<label> ...]
Stdlib only.
"""
import json, os, sys, statistics

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.abspath(os.path.join(HERE, '..', '..', '..'))


def proc_series(path):
    """Per-sample node CPU (cores), node cgroup memory, and per-process
    CPU (cores) / RSS (MiB) / threads for the frontend and search services."""
    if not os.path.exists(path):
        return []
    samples, cur = [], None
    for line in open(path):
        f = line.split()
        if not f:
            continue
        if f[0] == 'T' and len(f) >= 4:
            cur = {'t': float(f[1]), 'cpu_us': int(f[2]), 'mem': int(f[3]), 'p': {}}
            samples.append(cur)
        elif f[0] == 'P' and cur is not None and len(f) >= 7:
            cur['p'][f[1]] = (f[2], int(f[3]) + int(f[4]), int(f[5]), int(f[6]))
    out = []
    if not samples:
        return out
    t0 = samples[0]['t']
    for a, b in zip(samples, samples[1:]):
        dt = b['t'] - a['t']
        if dt <= 0:
            continue
        row = {'t_wall_s': round(b['t'] - t0, 1),
               'node_cpu_cores': round((b['cpu_us'] - a['cpu_us']) / 1e6 / dt, 2),
               'node_mem_mib': round(b['mem'] / 2**20)}
        for pid, (comm, ticks, rss, th) in b['p'].items():
            key = comm.split('_')[0]
            if key not in ('frontend', 'search'):
                continue
            if pid in a['p']:
                row[key + '_cpu_cores'] = round((ticks - a['p'][pid][1]) / 100 / dt, 2)
            row[key + '_rss_mib'] = round(rss / 1024)
            row[key + '_threads'] = th
        out.append(row)
    return out


def main():
    feas = json.load(open(sys.argv[1]))
    labels = sys.argv[2:]
    os.makedirs(os.path.join(HERE, 'trials'), exist_ok=True)
    trials = []
    for label in labels:
        d = os.path.join(HERE, 'out', label)
        tj = json.load(open(os.path.join(d, 'trial.json')))
        rpc = {}
        rp = os.path.join(d, 'rpc_config.json')
        if os.path.exists(rp) and open(rp).read().strip():
            rpc = json.load(open(rp))
            rpc['source'] = 'kubectl get configmap rpc after reset'
        else:
            # The read-back failed (apiserver briefly answered Forbidden after
            # the node recovered); use the values trial.sh patched in.
            hdr = open(os.path.join(d, 'runner.log')).readline()
            to, at = hdr.split('rpc=')[1].split()[0].split('/')
            rpc = {'GRPC_CLIENT_TIMEOUT': to, 'GRPC_CLIENT_RETRIES_ON_ERROR': at,
                   'source': 'values patched by trial.sh (read-back unavailable)'}
        ps = proc_series(os.path.join(d, 'sampler.txt'))
        lev = ''
        lp = os.path.join(d, 'levers.log')
        if os.path.exists(lp):
            ls = open(lp).read()
            tj['levers_log'] = ls.splitlines()
            if 'cpus -> ' in ls:
                lev = ls.split('cpus -> ')[1].split()[0]
        tj['rpc_config'] = rpc
        tj['process_series'] = ps
        json.dump(tj, open(os.path.join(HERE, 'trials', label + '.json'), 'w'), indent=1)
        v = tj['verdict']
        m = v['Metrics']
        ticks = tj['ticks']
        p = tj['protocol']
        def med(a, b, key='Goodput'):
            xs = [t[key] for t in ticks if a <= t['T'] < b]
            return round(statistics.median(xs), 3) if xs else None
        fr = [r for r in ps if 'frontend_rss_mib' in r]
        rl = open(os.path.join(d, 'runner.log')).read()
        iso = [l for l in rl.splitlines() if l.startswith('node ')]
        lags = [t['ScheduleLagPct'] for t in ticks]
        trials.append({
            'label': label,
            'round': 2 if iso else 1,
            'generator_and_node_isolation': iso[0] if iso else 'round 1: node --cpus 4 unpinned, generator unpinned, outputs on bind mount',
            # Diagnostic: seconds in which more than half of the scheduled
            # arrivals started late, i.e. the generator itself was stalled.
            'generator_stall_seconds_lag_gt_0_5': sum(1 for x in lags if x > 0.5),
            'ticks_with_lag_gt_0_05': sum(1 for x in lags if x > 0.05),
            'rpc_config': rpc,
            'base_rps': tj['base_rps'], 'surge': tj['surge'], 'seed': tj['seed'],
            'trigger_on': tj['surge'] != 1,
            'verdict': v['Class'],
            'verdict_without_hysteresis': tj['verdict_without_hysteresis']['Class'],
            'reason': v['Reason'],
            'G0': round(m['G0'], 3), 'min_G_trigger': round(m['MinGTrigger'], 3),
            'G_rec': round(m['GRec'], 3), 'hysteresis_recovered': m['HysteresisRecovered'],
            'baseline_cv': round(m['BaselineCV'], 4), 'generator_lag_mean': round(m['GeneratorLagMean'], 4),
            # Diagnostic only (computed here, not by the judge): the same
            # window medians the judge uses, reported so an INCONCLUSIVE trial
            # still shows what happened. Never counted as a verdict.
            'diagnostic_G0_median_baseline': med(p['WarmupEnd'], p['BaselineEnd']),
            'diagnostic_G_rec_median_last30_recovery': med(p['RecoveryEnd'] - 30, p['RecoveryEnd']),
            'diagnostic_G_median_hysteresis_low': med(p['RecoveryEnd'], p['RecoveryEnd'] + tj['phases']['HystLow']),
            'diagnostic_G_median_hysteresis_back_at_1x': med(p['RecoveryEnd'] + tj['phases']['HystLow'], p['RecoveryEnd'] + tj['phases']['HystLow'] + tj['phases']['HystBack']),
            'trigger': ('L1 surge x%g' % tj['surge'] if tj['surge'] != 1 else 'none') + (' + node CPU cap %s core(s) for the trigger window' % lev if lev else ''),
            'median_G_hysteresis_back_at_1x': med(p['HysteresisEnd'] - 60, p['HysteresisEnd']) if p.get('HysteresisEnd') else None,
            'frontend_rss_mib_max': max((r['frontend_rss_mib'] for r in fr), default=None),
            'node_cpu_cores_max': max((r['node_cpu_cores'] for r in ps), default=None),
            'protocol': p,
            'goodput_per_s': [round(t['Goodput'], 3) for t in ticks],
            'offered_rps_per_s': [round(t['OfferedRPS']) for t in ticks],
            'p99_ms_per_s': [round(t['P99MS']) for t in ticks],
            'trial_file': 'bench/external/sregym/trials/' + label + '.json',
        })

    def rule(cfg_timeout):
        """Section 8.3 per (rpc config, trigger) group. INCONCLUSIVE trials
        never count either way (spec 8.2), so a group with fewer than 3
        conclusive trigger trials cannot be REFUTED."""
        ctl = [t for t in trials if not t['trigger_on'] and t['rpc_config'].get('GRPC_CLIENT_TIMEOUT') == cfg_timeout]
        stable = sum(1 for t in ctl if t['verdict'] == 'STABLE')
        groups = {}
        for t in trials:
            if t['trigger_on'] and t['rpc_config'].get('GRPC_CLIENT_TIMEOUT') == cfg_timeout:
                groups.setdefault(t['trigger'], []).append(t)
        res = {'control_trials': len(ctl), 'control_stable': stable,
               'control_verdicts': {t['label']: t['verdict'] for t in ctl}, 'by_trigger': {}}
        for trig, ts in groups.items():
            meta = sum(1 for t in ts if t['verdict'].startswith('METASTABLE'))
            conclusive = [t for t in ts if t['verdict'] != 'INCONCLUSIVE']
            res['by_trigger'][trig] = {
                'verdicts': {t['label']: t['verdict'] for t in ts},
                'metastable': meta, 'conclusive_trials': len(conclusive),
                'section_8_3': ('CONFIRMED' if meta >= 2 and stable >= 2
                                else 'REFUTED' if len(conclusive) >= 3 and meta == 0 else 'UNRESOLVED')}
        return res

    out = {
        'id': 'S_sregym',
        'stretch_goal': 'S1 (spec 2.2, 14.2)',
        'drill': 'SREGym load_spike_rpc_retry_storm on Blueprint Hotel Reservation (DeathStarBench hotelReservation compiled with Blueprint)',
        'feasibility': feas,
        'thresholds_source': 'configs/judge.yaml',
        'commands': {
            'trial': 'bench/external/sregym/trial.sh <label> <base_rps> <surge> <seed> <rpc_timeout> <rpc_attempts> [trigger_cpus] (batch.sh plan1.txt / plan2.txt / plan3.txt; ctl-drill-500 and A1 were run directly with trial.sh before pre-warm and batch existed: ctl-drill-500 without pre-warm)',
            'aggregate': 'python3 bench/external/sregym/aggregate.py feasibility.json ' + ' '.join(labels),
        },
        'section_8_3_summary': 'UNRESOLVED: the 3x surge + node CPU cap trigger shows the METASTABLE_STUCK shape in 2 of 2 runs (T4, T6) but both are INCONCLUSIVE on the generator-lag gate (2.1%, 3.0% > 2%); no confirmation claimed.',
        'drill_config': rule('50ms'),
        'fixed_config_1s_1_attempt': rule('1s'),
        'trials': trials,
    }
    json.dump(out, open(os.path.join(REPO, 'results', 'S_sregym.json'), 'w'), indent=1)
    for t in trials:
        print(t['label'], t['rpc_config'], t['verdict'], 'G0', t['G0'], 'minG', t['min_G_trigger'], 'Grec', t['G_rec'],
              'lag', t['generator_lag_mean'], 'feRSSmax', t['frontend_rss_mib_max'])
    print('drill', out['drill_config'])
    print('fixed', out['fixed_config_1s_1_attempt'])


if __name__ == '__main__':
    main()
