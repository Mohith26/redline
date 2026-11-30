"""Generate compose/compose.yaml from SREGym's Blueprint Hotel Reservation
Kubernetes manifests (src/BlueprintHotelReservation/kubernetes, pinned copy).

Same images (by digest), same env (service ConfigMap + the rpc ConfigMap),
same service names, so it is the docker compose twin of the kind deployment.
Only additions: per-container memory limits (the Docker VM is shared) and the
rpc values taken from RPC_TIMEOUT / RPC_ATTEMPTS (default: SREGym's drill
values 50ms / 30). jaeger is skipped as in deploy.sh.
"""
import os, sys, glob, yaml
here = os.path.dirname(os.path.abspath(__file__))
src = os.path.join(here, '..', 'src', 'BlueprintHotelReservation', 'kubernetes')
docs = []
for f in sorted(glob.glob(os.path.join(src, '*', '*.yaml')) + [os.path.join(src, 'rpc-configmap.yaml')]):
    if '/jaeger/' in f:
        continue
    docs += [d for d in yaml.safe_load_all(open(f)) if d]
cms = {d['metadata']['name']: d.get('data', {}) for d in docs if d['kind'] == 'ConfigMap'}
cms['rpc'] = {'GRPC_CLIENT_TIMEOUT': os.environ.get('RPC_TIMEOUT', '50ms'),
              'GRPC_CLIENT_RETRIES_ON_ERROR': os.environ.get('RPC_ATTEMPTS', '30')}
mem = {'mongo': '384m', 'memcached': '64m'}
services = {}
for d in docs:
    if d['kind'] != 'Deployment':
        continue
    spec = d['spec']['template']['spec']
    c = spec['containers'][0]
    name = spec.get('hostname') or d['metadata']['name']
    env = {}
    for ef in c.get('envFrom', []):
        env.update(cms[ef['configMapRef']['name']])
    img = c['image']
    s = {'image': img, 'mem_limit': ('768m' if name == 'frontend-service' else mem.get(img.split(':')[0], '256m')),
         'labels': {'redline.managed': 'true'}}
    if env:
        s['environment'] = dict(sorted(env.items()))
    if name == 'frontend-service':
        s['ports'] = ['127.0.0.1:${RL_SREGYM_PORT:-18490}:2000']
    services[name] = s
yaml.safe_dump({'name': 'rl-sregym-compose', 'services': dict(sorted(services.items()))},
               sys.stdout, sort_keys=False, default_flow_style=False)
