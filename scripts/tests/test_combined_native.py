"""Combined evidence must include retry of the same receipt and ACK."""
import copy
import sys
from pathlib import Path
import unittest

sys.path.insert(0,str(Path(__file__).resolve().parents[1]))
from integration.cross_combined import check_transport


class CombinedTests(unittest.TestCase):
    def setUp(self):
        ack = dict(message_id='m',seq='1',duplicate=False)
        post = dict(method='POST',device='alice',path='/api/v1/groups/g/messages',status=200,device_headers=True)
        read = dict(method='PUT',path='/api/v1/conversations/g/read',device='ios',
                    body_sha256='a'*64,device_headers=True)
        self.events=[dict(post,n=1,ack=ack,downstream_dropped=True),
                     dict(post,n=2,ack=dict(ack,duplicate=True),downstream_dropped=False),
                     dict(read,n=3,status=503,elapsed_ms=1,injected=True),
                     dict(read,n=4,status=200,elapsed_ms=2300,injected=False)]
    def check(self,events):
        check_transport(events,'g','alice','ios','m')

    def test_matching(self):
        self.check(self.events)

    def test_missing_switched_or_replayed(self):
        for i,key,value in [(0,'downstream_dropped',False),(1,'device','ios'),(1,'ack',self.events[0]['ack']),
                            (2,'injected',False),(3,'body_sha256','b'*64),(3,'device','android'),
                            (3,'elapsed_ms',100),(3,'n',2)]:
            events=copy.deepcopy(self.events)
            events[i][key]=value
            with self.subTest(key=key),self.assertRaises(ValueError):
                self.check(events)
        for i in range(4):
            with self.assertRaises(ValueError):
                self.check(self.events[:i]+self.events[i+1:])
