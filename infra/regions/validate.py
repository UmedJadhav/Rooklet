"""Offline contract checks only; not a CloudFormation service validation/apply."""
import json,pathlib,re
root=pathlib.Path(__file__).parent
t=json.loads((root/'execution-region.json').read_text())
assert t['Metadata']=={'ABI':'function-abi-v1','Wazero':'v1.12.0','Go':'1.27.1','ActorWire':1,'RegionCount':2,'ControlWrites':'single authoritative control region'}
parameters=t['Parameters'];resources=t['Resources']
assert len([r for r in resources.values() if r['Type']=='AWS::EC2::Instance'])==3
for r in resources.values():
    if r['Type']=='AWS::EC2::Instance':
        p=r['Properties'];assert p['MetadataOptions']['HttpTokens']=='required'
        assert p['BlockDeviceMappings'][0]['Ebs']['Encrypted']
        assert '${RuntimeSHA256}' in p['UserData']['Fn::Base64']['Fn::Sub']
def check(value):
    if isinstance(value,dict):
        if 'Ref' in value: assert value['Ref'] in parameters or value['Ref'] in resources
        for v in value.values():check(v)
    if isinstance(value,list):
        for v in value:check(v)
check(t)
assert '0.0.0.0/0' not in json.dumps(t)
assert 'Hollywood' not in (root/'region-bootstrap.sh').read_text()
print('PASS offline JSON/reference/runtime/encryption/ingress checks; no provider validation or apply')
